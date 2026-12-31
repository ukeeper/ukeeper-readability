// Package extractor uses readeck/go-readability and local rules to get articles
package extractor

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	readeck "codeberg.org/readeck/go-readability/v2"
	"github.com/PuerkitoBio/goquery"
	log "github.com/go-pkgz/lgr"
	"go.mongodb.org/mongo-driver/v2/bson"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"

	"github.com/ukeeper/ukeeper-readability/datastore"
)

//go:generate moq -out mocks/rules.go -pkg mocks -skip-ensure -fmt goimports . Rules

// Rules interface with all methods to access datastore
type Rules interface {
	Get(ctx context.Context, rURL string) (datastore.Rule, bool)
	GetByID(ctx context.Context, id bson.ObjectID) (datastore.Rule, bool)
	Save(ctx context.Context, rule datastore.Rule) (datastore.Rule, error)
	SaveIfAbsent(ctx context.Context, rule datastore.Rule) (bool, error)
	Disable(ctx context.Context, id bson.ObjectID) error
	All(ctx context.Context) []datastore.Rule
}

// UReadability implements fetcher & extractor for local readability-like functionality
type UReadability struct {
	TimeOut     time.Duration
	SnippetSize int
	Rules       Rules
	Retriever   Retriever // default retriever; when nil a cached HTTPRetriever is used
	CFRetriever Retriever // optional Cloudflare Browser Rendering retriever; when set, enables routing
	CFRouteAll  bool      // route every request through CFRetriever (requires CFRetriever != nil)
	CFFallback  bool      // retry through CFRetriever when the default retriever's fetch is refused with 403 or 429
	Archive     Retriever // fetches the Wayback Machine copy for rules with UseArchive; when nil a cached ArchiveRetriever is used

	OpenAI           OpenAIClient // enables GenerateSummary when set
	OpenAIModel      string       // defaults to DefaultOpenAIModel
	SummaryPrompt    string       // defaults to DefaultSummaryPrompt
	MaxContentLength int          // max characters of article text sent for summarizing, 0 for no limit
	Summaries        Summaries    // optional summary cache

	defaultRetrieverOnce sync.Once
	defaultRetriever     Retriever
	defaultArchiveOnce   sync.Once
	defaultArchive       Retriever

	imgClientOnce sync.Once
	imgClient     *http.Client
}

// retriever returns the configured default Retriever, creating a cached HTTPRetriever if nil
func (f *UReadability) retriever() Retriever {
	if f.Retriever != nil {
		return f.Retriever
	}
	f.defaultRetrieverOnce.Do(func() {
		f.defaultRetriever = &HTTPRetriever{Timeout: f.TimeOut}
	})
	return f.defaultRetriever
}

// archiveRetriever returns the configured Archive retriever, creating a cached ArchiveRetriever if nil
func (f *UReadability) archiveRetriever() Retriever {
	if f.Archive != nil {
		return f.Archive
	}
	f.defaultArchiveOnce.Do(func() {
		f.defaultArchive = &ArchiveRetriever{Timeout: f.TimeOut}
	})
	return f.defaultArchive
}

// fetchPlan is how a page is fetched and read, decided once from the request URL, the rule and the routing
// settings: the address to fetch, the retriever, whether a refusal is retried through Cloudflare, and the site
// whose code reads the page
type fetchPlan struct {
	url        string    // the address to fetch, the site's own when its code reads the page
	retriever  Retriever // the Wayback Machine, CFRetriever or the default retriever
	cfFallback bool      // a 403 or 429 from the retriever is retried through CFRetriever
	site       site      // the site of the request URL, nil for any other page
}

// plan decides how to fetch reqURL. the Wayback Machine fetches the page for a rule that asks for it, whatever else
// is set; else CFRetriever, when it is set and CFRouteAll is true, the rule asks for Cloudflare or the page is on a
// site that needs a browser, which no rule changes; else the default retriever, whose refusals go through
// Cloudflare when CFFallback is set. a site's page is fetched from the address the site gives, such as Reddit's www
// host, unless a rule with a selector reads it from the host it was written for, or the site needs a browser and
// none is set
func (f *UReadability) plan(reqURL string, rule *datastore.Rule) fetchPlan {
	p := fetchPlan{url: reqURL, site: siteFor(reqURL)}
	browser := p.site != nil && p.site.browser()
	if p.site != nil && !hasSelector(rule) && (f.CFRetriever != nil || !browser) {
		p.url = p.site.fetchURL(reqURL)
	}
	switch {
	case rule != nil && rule.UseArchive:
		p.retriever = f.archiveRetriever()
	case f.CFRetriever != nil && (f.CFRouteAll || rule != nil && rule.UseCloudflare || browser):
		p.retriever = f.CFRetriever
	default:
		p.retriever = f.retriever()
		p.cfFallback = f.CFFallback && f.CFRetriever != nil
	}
	return p
}

// useCFFallback reports whether a failed direct fetch is retried through CFRetriever: CFFallback is set and the
// target refused the fetch with 403 or 429, as bot checks do
func (f *UReadability) useCFFallback(err error) bool {
	if !f.CFFallback || f.CFRetriever == nil {
		return false
	}
	var statusErr *TargetStatusError
	if !errors.As(err, &statusErr) {
		return false
	}
	return statusErr.Code == http.StatusForbidden || statusErr.Code == http.StatusTooManyRequests
}

// retrieveFallback fetches the page through CFRetriever after the default retriever was refused with refusal.
// a status the target gives Cloudflare's browser is returned as it is, and so is Cloudflare being unavailable for
// now (ErrUnavailable), so the caller asks again later; any other Cloudflare failure returns the original refusal,
// so the caller still learns the target's status
func (f *UReadability) retrieveFallback(ctx context.Context, reqURL string, refusal error) (*RetrieveResult, error) {
	log.Printf("[INFO] %v, retrying through Cloudflare Browser Rendering", refusal)
	result, err := f.CFRetriever.Retrieve(ctx, reqURL)
	if err == nil {
		return result, nil
	}
	if _, ok := errors.AsType[*TargetStatusError](err); ok || errors.Is(err, ErrUnavailable) {
		return nil, err
	}
	log.Printf("[WARN] cloudflare fallback for %s failed, error=%v", reqURL, err)
	return nil, refusal
}

// schemeHTTP and schemeHTTPS are the URL schemes of web addresses
const (
	schemeHTTP  = "http"
	schemeHTTPS = "https"
)

// isWebURL reports whether s is an absolute http or https URL
func isWebURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == schemeHTTP || u.Scheme == schemeHTTPS) && u.Host != ""
}

// Response from api calls
type Response struct {
	Summary     string   `json:"summary,omitempty"`
	Content     string   `json:"content"`
	Rich        string   `json:"rich_content"`
	Domain      string   `json:"domain"`
	URL         string   `json:"url"`
	Title       string   `json:"title"`
	Excerpt     string   `json:"excerpt"`
	Image       string   `json:"lead_image_url"`
	PageImage   string   `json:"page_image,omitempty"` // the picture the page declares for itself, as og:image
	Parser      string   `json:"parser,omitempty"`     // what read the article: site:<name>, rule, readeck, readeck-hidden or media-only
	AllImages   []string `json:"images"`
	AllLinks    []string `json:"links"`
	ContentType string   `json:"type"`
	Charset     string   `json:"charset"`

	// when the page says its article was published and last modified, left out when it does not
	DatePublished time.Time `json:"date_published,omitzero"`
	DateModified  time.Time `json:"date_modified,omitzero"`

	mediaPrefix string // RetrieveResult.MediaPrefix of the fetched page
}

// ErrNotPageURL is returned by ExtractHTML for a URL which is not an absolute http or https URL
var ErrNotPageURL = errors.New("not an http or https page URL")

var (
	reLinks  = regexp.MustCompile(`(href|src|action|background)="([^"]*)"`)
	reSpaces = regexp.MustCompile(`\s+`)
	// a lowercase letter, a full stop and an uppercase letter: two sentences run together, unlike a
	// domain or file name such as github.com or README.md
	reJoinedSentence = regexp.MustCompile(`(\p{Ll})\.(\p{Lu})`)
)

const (
	userAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/16.4 Safari/605.1.15"
)

// Extract fetches page and retrieves article
func (f *UReadability) Extract(ctx context.Context, reqURL string) (*Response, error) {
	return f.extractWithRules(ctx, reqURL, nil)
}

// ExtractByRule fetches page and retrieves article using a specific rule
func (f *UReadability) ExtractByRule(ctx context.Context, reqURL string, rule *datastore.Rule) (*Response, error) {
	return f.extractWithRules(ctx, reqURL, rule)
}

// ExtractHTML retrieves the article from the html of reqURL a client already has, such as a page as a browser
// shows it to a logged-in reader, without fetching the page. The rule for the URL applies as for a fetched page.
// The html is taken as UTF-8, which is what a browser or a JSON body gives.
func (f *UReadability) ExtractHTML(ctx context.Context, reqURL, body string) (*Response, error) {
	u, err := url.Parse(reqURL)
	if err != nil || !isWebURL(reqURL) || u.Hostname() == "" {
		return nil, fmt.Errorf("%w: %q", ErrNotPageURL, reqURL)
	}
	log.Printf("[INFO] extract supplied html of %s, %d bytes", reqURL, len(body))

	var rule *datastore.Rule
	if f.Rules != nil {
		if r, found := f.Rules.Get(ctx, reqURL); found {
			rule = &r
		}
	}
	rb := &Response{URL: reqURL, ContentType: DefaultContentType, Charset: DefaultEncoding}
	// a page of a site with code of its own, as a Reddit post or a Hacker News thread, is read as a fetched one is
	body, rule, parser := f.siteArticle(fetchPlan{url: reqURL, site: siteFor(reqURL)}, rb, body, rule)
	return f.parse(ctx, reqURL, body, rb, rule, parser)
}

// extractWithRules is the core function that handles extraction with or without a specific rule
func (f *UReadability) extractWithRules(ctx context.Context, reqURL string, rule *datastore.Rule) (*Response, error) {
	log.Printf("[INFO] extract %s", reqURL)

	// look up a rule by domain once up front (unless one was explicitly passed) so retriever
	// selection and getContent share the same lookup instead of paying for two round-trips.
	if rule == nil && f.Rules != nil {
		if r, found := f.Rules.Get(ctx, reqURL); found {
			rule = &r
		}
	}

	p := f.plan(reqURL, rule)
	rb, body, err := f.fetch(ctx, p)
	if err != nil {
		return nil, err
	}
	body, rule, parser := f.siteArticle(p, rb, body, rule)
	return f.parse(ctx, reqURL, body, rb, rule, parser)
}

// siteArticle turns a fetched page of a site with code of its own, by the final URL or else the request URL, into
// the article the site makes, with the rule that reads it and the parser name "site:<name>". a rule with a selector
// reads the page itself while its selector finds an article; when it does not, the site's code reads the page. a
// page the site's code cannot read goes to the general parser with a warning. rb.URL takes the address the site
// gives for the article. other pages are returned as they are, with no parser name
func (f *UReadability) siteArticle(p fetchPlan, rb *Response, body string, rule *datastore.Rule) (page string, read *datastore.Rule, parser string) {
	s := siteFor(rb.URL)
	if s == nil {
		s = p.site
	}
	if s == nil {
		return body, rule, ""
	}
	if hasSelector(rule) {
		res, err := extractWithSelector(body, rule.Content, rule.Excludes)
		if err == nil && hasArticle(res) {
			return body, rule, ""
		}
		log.Printf("[WARN] the rule for %s found no article in %s, reading it with the %s code", rule.Domain, rb.URL, s.name())
	}
	page, finalURL, ok := s.article(body, rb.URL)
	if !ok {
		log.Printf("[WARN] the %s code could not read %s, using the general parser", s.name(), rb.URL)
		return body, rule, ""
	}
	rb.URL = finalURL
	return page, siteArticleRule, parserSite + s.name()
}

// fetch retrieves the page as the plan says and converts it to utf8, returning a Response with the final URL,
// content type and charset set
func (f *UReadability) fetch(ctx context.Context, p fetchPlan) (rb *Response, body string, err error) {
	result, err := p.retriever.Retrieve(ctx, p.url)
	if err != nil && p.cfFallback && f.useCFFallback(err) {
		result, err = f.retrieveFallback(ctx, p.url, err)
	}
	if err != nil {
		return nil, "", err
	}
	rb = &Response{URL: result.URL, mediaPrefix: result.MediaPrefix}
	rb.ContentType, rb.Charset, body = f.toUtf8(result.Body, result.Header)
	return rb, body, nil
}

// parse extracts the article from the fetched body into rb, using the rule when it is given; parser names a site
// whose code made the body, empty for a page as fetched
func (f *UReadability) parse(ctx context.Context, reqURL, body string, rb *Response, rule *datastore.Rule, parser string) (*Response, error) {
	var read string
	rb.Content, rb.Rich, read = f.readContent(body, rb.URL, rule)
	if rb.Parser = parser; parser == "" {
		rb.Parser = read
	}

	dbody, err := goquery.NewDocumentFromReader(strings.NewReader(body))
	if err != nil {
		return nil, err
	}

	// the same white space getText collapses, so it finds the title in the text
	rb.Title = strings.TrimSpace(reSpaces.ReplaceAllString(dbody.Find("title").First().Text(), " "))

	finalURL, err := url.Parse(rb.URL)
	if err != nil {
		return nil, fmt.Errorf("parse final URL %q: %w", rb.URL, err)
	}
	rb.Domain = finalURL.Host
	rb.DatePublished, rb.DateModified = pageDates(dbody, finalURL, time.Now())

	// readeck has already dropped a heading that repeats the title; taking the title out again would cut it from
	// the body, so it is taken out only of what the other parsers give
	title := rb.Title
	if strings.HasPrefix(rb.Rich, readeckWrapper) || strings.HasPrefix(rb.Parser, parserSite) {
		title = ""
	}
	rb.Content = f.getText(rb.Content, title)
	rb.Rich, rb.AllLinks = f.normalizeLinks(rb.Rich, finalURL)
	rb.Excerpt = f.getSnippet(rb.Content)
	darticle, err := goquery.NewDocumentFromReader(strings.NewReader(rb.Rich))
	if err != nil {
		log.Printf("[WARN] failed to create document from reader, error=%v", err)
		return nil, err
	}
	if im, allImages, ok := f.extractPics(ctx, darticle.Find("img"), reqURL); ok {
		rb.Image = im
		rb.AllImages = allImages
	}
	rb.PageImage = metaImage(dbody, finalURL)
	if rb.Image == "" {
		rb.Image = rb.PageImage
	}
	if rb.mediaPrefix != "" {
		// after extractPics, which probes the pictures, so the probes do not all go to the archive at once
		rb.Rich = prefixMedia(rb.Rich, finalURL, rb.mediaPrefix)
		rb.Image = prefixMediaURL(rb.Image, rb.mediaPrefix)
		rb.PageImage = prefixMediaURL(rb.PageImage, rb.mediaPrefix)
		for i := range rb.AllImages {
			rb.AllImages[i] = prefixMediaURL(rb.AllImages[i], rb.mediaPrefix)
		}
	}

	log.Printf("[INFO] completed for %s, url=%s", rb.Title, rb.URL)
	return rb, nil
}

// hasArticle reports whether the html extracted by a rule holds something to read or look at: text, or a picture,
// video or embed. a match that is only whitespace or comments holds neither
func hasArticle(rich string) bool {
	if strings.TrimSpace(htmlText(rich)) != "" {
		return true
	}
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(rich))
	if err != nil {
		return false
	}
	return doc.Find("img, picture, video, audio, iframe, embed, object, svg").Length() > 0
}

// metaImage returns the page's declared preview image (og:image, also when declared with name=, twitter:image or
// link rel=image_src) as an absolute http(s) URL, or an empty string when the page declares none. it is the lead
// image for an article whose extracted content holds no picture.
func metaImage(doc *goquery.Document, base *url.URL) string {
	for _, sel := range []string{
		`meta[property="og:image"]`, `meta[property="og:image:url"]`, `meta[property="og:image:secure_url"]`,
		`meta[name="og:image"]`,
		`meta[name="twitter:image"]`, `meta[name="twitter:image:src"]`, `link[rel~="image_src"]`,
	} {
		attr := "content"
		if strings.HasPrefix(sel, "link") {
			attr = attrHref
		}
		for _, node := range doc.Find(sel).EachIter() {
			val := strings.TrimSpace(node.AttrOr(attr, ""))
			if val == "" {
				continue
			}
			u, err := base.Parse(val)
			if err != nil || (u.Scheme != schemeHTTP && u.Scheme != schemeHTTPS) {
				continue
			}
			return u.String()
		}
	}
	return ""
}

// extractWithSelector returns the inner HTML of every element matching the selector, one per line, so the text
// of one match never runs into the next, without the elements inside those matches that match any of the excludes
// selectors. Excludes are looked for only inside the matches, all of them before anything is removed, so their
// order doesn't matter; a match nested inside an excluded element is skipped. Blank excludes are ignored
func extractWithSelector(body, selector string, excludes []string) (string, error) {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(body))
	if err != nil {
		return "", err
	}
	matches := doc.Find(selector)
	var excludedNodes []*html.Node
	for _, ex := range excludes {
		if ex = strings.TrimSpace(ex); ex != "" {
			excludedNodes = append(excludedNodes, matches.Find(ex).Nodes...)
		}
	}
	excluded := doc.FindNodes(excludedNodes...)
	kept := matches.FilterFunction(func(_ int, s *goquery.Selection) bool {
		n := s.Get(0)
		return excluded.IndexOfNode(n) < 0 && !excluded.Contains(n)
	})
	excluded.Remove()
	kept.Each(func(_ int, s *goquery.Selection) { collapseVariants(s) })

	// each match keeps its own tags, so a heading stays a heading and a paragraph block stays a block
	var parts []string
	kept.Each(func(_ int, s *goquery.Selection) {
		if inner, err := s.Html(); err != nil || inner == "" {
			return
		}
		if h, err := goquery.OuterHtml(s); err == nil {
			parts = append(parts, h)
		}
	})
	return strings.Join(parts, "\n"), nil
}

// minReadeckText is the length of text, in characters, below which readeck parses the page again with its hidden
// elements shown: a page that keeps its article hidden until a script shows it can leave readeck with a
// placeholder or a caption
const minReadeckText = 250

// textLen returns the length of the text of an html fragment, in characters, with each run of whitespace counted
// as one space, so indentation and line breaks in the markup do not count as text
func textLen(h string) int {
	return utf8.RuneCountInString(strings.TrimSpace(reSpaces.ReplaceAllString(htmlText(h), " ")))
}

// reAnyEmbed makes readeck keep every embed, and not only those of the video sites it knows;
// readeck matches it against the embed's attribute values
var reAnyEmbed = regexp.MustCompile(`.`)

// readeckWrapper starts the html readeck gives: its article wrapped in one element
const readeckWrapper = `<div id="readability-page-1"`

// prepareForReadeck adjusts elements readeck would drop although they are part of the article. it removes
// aria-hidden from paragraphs and iframes, which some sites hide that way until a script shows them, and turns a
// paragraph or div that holds a video, audio or iframe element and no text into a figure: readeck deletes such
// paragraphs and divs, and keeps figures. it also takes the class off every heading: readeck deletes an element
// whose class reads as page furniture, and sites name their section headings that way, as Substack's
// header-anchor-post or a block-header, so a post lost all its headings
func prepareForReadeck(n *html.Node) {
	if n.Type == html.ElementNode {
		if isHeading(n) {
			unclassHeading(n)
		}
		if n.DataAtom == atom.P || n.DataAtom == atom.Iframe {
			attrs := n.Attr[:0]
			for _, a := range n.Attr {
				if a.Key != ariaHidden {
					attrs = append(attrs, a)
				}
			}
			n.Attr = attrs
		}
		if (n.DataAtom == atom.P || n.DataAtom == atom.Div) && hasMedia(n) && !hasText(n) {
			n.Data, n.DataAtom = "figure", atom.Figure
		}
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		prepareForReadeck(c)
	}
}

// keepPictures adjusts the page so that readeck keeps pictures it would drop, and reports whether it changed
// anything. it shows a hidden tab panel that holds a figure with a picture and some text, such as a chart with its
// caption: a page shows one panel at a time, and readeck skips the hidden ones. panels of text alone, mostly
// carousels of quotes, stay hidden, and so do panels of pictures without text, which readeck deletes with the
// picture already shown. then it replaces a button that holds a picture with alt text which the page shows
// nowhere else, such as one opening the picture full size, with what the button holds, since readeck deletes
// buttons; a button whose pictures are shown elsewhere, such as a thumbnail that picks the picture a gallery shows,
// or are decoration, goes with readeck. in a figure caption it unwraps the formatting around a link, with
// liftCaptionLinks. readeck can still delete what holds the pictures, as it does with two or more pictures and no
// paragraph, so readeckArticle uses the result only when it loses no picture and no text
func keepPictures(doc *html.Node) bool {
	changed := liftCaptionLinks(doc)
	changed = showTabPanels(doc) || changed
	shown := map[string]bool{}
	picturesOutsideButtons(doc, shown)
	return unwrapPictureButtons(doc, shown, false) || changed
}

// showTabPanels shows each hidden tab panel in n that holds a figure with a picture and some text, and reports
// whether there was one
func showTabPanels(n *html.Node) bool {
	changed := false
	if n.Type == html.ElementNode && attrValue(n, "role") == "tabpanel" && isHidden(n) && hasFigurePicture(n) && hasText(n) {
		removeHiding(n)
		changed = true
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		changed = showTabPanels(c) || changed
	}
	return changed
}

// unwrapPictureButtons replaces each shown button in n that holds a picture with alt text and a source not in shown
// with what it holds, without the decoration (svg icons included) and the pictures in shown it holds, and adds its pictures to shown; it
// reports whether there was
// one. a tab, which picks a panel that holds the picture, and a button inside a link stay with readeck; inLink reports
// whether n is inside a link
func unwrapPictureButtons(n *html.Node, shown map[string]bool, inLink bool) bool {
	changed := false
	for c := n.FirstChild; c != nil; {
		next := c.NextSibling
		switch {
		case c.Type == html.ElementNode && c.DataAtom == atom.Button && !inLink && !isHidden(c) &&
			attrValue(c, "role") != "tab" && hasNewPicture(c, shown):
			for gc := c.FirstChild; gc != nil; gc = c.FirstChild {
				c.RemoveChild(gc)
				if gc.Type == html.ElementNode && (gc.DataAtom == atom.Svg || (gc.DataAtom == atom.Img && !keepNewPicture(gc, shown))) {
					continue
				}
				n.InsertBefore(gc, c)
				keepNewPictures(gc, shown)
				unwrapPictureButtons(gc, shown, inLink)
			}
			n.RemoveChild(c)
			changed = true
		default:
			changed = unwrapPictureButtons(c, shown, inLink || (c.Type == html.ElementNode && c.DataAtom == atom.A)) || changed
		}
		c = next
	}
	return changed
}

// keepNewPictures removes from n each img element that keepNewPicture rejects, and each svg element, an icon beside
// the picture
func keepNewPictures(n *html.Node, shown map[string]bool) {
	for c := n.FirstChild; c != nil; {
		next := c.NextSibling
		if c.Type == html.ElementNode && (c.DataAtom == atom.Svg || (c.DataAtom == atom.Img && !keepNewPicture(c, shown))) {
			n.RemoveChild(c)
		} else {
			keepNewPictures(c, shown)
		}
		c = next
	}
}

// keepNewPicture reports whether img element n, taken out of a button, stays: a content picture, as isContentPicture
// tells, that is not in shown. a picture that stays is added to shown, so the page holds it once
func keepNewPicture(n *html.Node, shown map[string]bool) bool {
	key := pictureKey(pictureSource(n))
	if !isContentPicture(n) || shown[key] {
		return false
	}
	shown[key] = true
	return true
}

// isContentPicture reports whether img element n is a picture of the article and not decoration: it has a source and
// alt text, and does not look like an icon. an empty alt marks a picture as decoration, such as the icon of a button
// with a label
func isContentPicture(n *html.Node) bool {
	return pictureSource(n) != "" && strings.TrimSpace(attrValue(n, "alt")) != "" && !isIcon(n)
}

// isIcon reports whether img element n looks like an icon: its source is svg, or it declares a width or height under
// 64 pixels
func isIcon(n *html.Node) bool {
	src := strings.ToLower(pictureSource(n))
	if path, _, _ := strings.Cut(src, "?"); strings.HasSuffix(path, ".svg") || strings.HasPrefix(src, "data:image/svg") {
		return true
	}
	for _, key := range sizeAttrs {
		if size, err := strconv.Atoi(strings.TrimSuffix(strings.TrimSpace(attrValue(n, key)), "px")); err == nil && size < 64 {
			return true
		}
	}
	return false
}

// sourceAttrs are the attributes in which an img element names its picture, in the order pictureSource reads them
var sourceAttrs = []string{"src", attrDataSrc, "srcset", "data-srcset"}

// pictureSource returns the source of img element n: its src, data-src, srcset or data-srcset, the first one set
func pictureSource(n *html.Node) string {
	for _, key := range sourceAttrs {
		if v := attrValue(n, key); v != "" {
			return v
		}
	}
	return ""
}

// reSizeSuffix matches a size or thumbnail suffix at the end of a picture's file name, as in photo-150x150.jpg
var reSizeSuffix = regexp.MustCompile(`(?i)[-_](\d+x\d+|thumb|thumbnail)(\.[a-z0-9]+)$`)

// pictureKey returns what tells a picture from another for a source: the first address of a srcset, the address
// inside a /cdn-cgi/image/<options>/ proxy, without the query parameters that size or encode it and with no size or thumbnail suffix, so a thumbnail and the picture it stands for have one key
func pictureKey(src string) string {
	if fields := strings.Fields(src); len(fields) > 0 {
		src = strings.TrimSuffix(fields[0], ",")
	}
	if _, inner, found := strings.Cut(src, "/cdn-cgi/image/"); found {
		if _, rest, ok := strings.Cut(inner, "/"); ok {
			src = rest
		}
	}
	src, _, _ = strings.Cut(src, "#")
	src, query, _ := strings.Cut(src, "?")
	src = reSizeSuffix.ReplaceAllString(src, "$2")
	params, err := url.ParseQuery(query)
	if err != nil {
		return src
	}
	for name := range params {
		if resizeParams[strings.ToLower(name)] {
			params.Del(name)
		}
	}
	if len(params) > 0 {
		src += "?" + params.Encode()
	}
	return src
}

// sizeAttrs are the attributes in which an img element declares its size
var sizeAttrs = []string{"width", "height"}

// resizeParams are the query parameters with which image services size or encode a picture, which pictureKey drops
var resizeParams = map[string]bool{"w": true, "h": true, sizeAttrs[0]: true, sizeAttrs[1]: true, "q": true, "quality": true,
	"fit": true, "crop": true, "auto": true, "fm": true, "format": true, "dpr": true, "resize": true, "size": true,
	"s": true, "rect": true, "ssl": true}

// picturesOutsideButtons adds to shown the source of every img element in n the page shows: one that is not inside
// a button, a template or a hidden element; it is keyed with pictureKey. a picture in a dialog that is not open, such
// as a lightbox, counts as shown: readeck keeps such a dialog
func picturesOutsideButtons(n *html.Node, shown map[string]bool) {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type != html.ElementNode || c.DataAtom == atom.Button || c.DataAtom == atom.Template || isHidden(c) {
			continue
		}
		if src := pictureSource(c); c.DataAtom == atom.Img && src != "" {
			shown[pictureKey(src)] = true
		}
		picturesOutsideButtons(c, shown)
	}
}

// hasNewPicture reports whether n holds an img element that is a content picture, as isContentPicture tells, with a
// source that is not in shown
func hasNewPicture(n *html.Node, shown map[string]bool) bool {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type != html.ElementNode {
			continue
		}
		if c.DataAtom == atom.Img && isContentPicture(c) && !shown[pictureKey(pictureSource(c))] {
			return true
		}
		if hasNewPicture(c, shown) {
			return true
		}
	}
	return false
}

// keepsPictures reports whether the html fragment article holds every picture of the fragment plain
func keepsPictures(article, plain string) bool {
	have := pictureSet(article)
	for src := range pictureSet(plain) {
		if !have[src] {
			return false
		}
	}
	return true
}

// pictureSet returns the media sources in an html fragment, as they are: each src, data-src, srcset, data-srcset and
// poster of any element, so pictures, sources, video and embeds count, and pictures that share a placeholder src stay
// apart
func pictureSet(h string) map[string]bool {
	srcs := map[string]bool{}
	doc, err := html.Parse(strings.NewReader(h))
	if err != nil {
		return srcs
	}
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			for _, key := range append(sourceAttrs, attrPoster) {
				if v := attrValue(n, key); v != "" {
					srcs[n.Data+" "+key+"="+v] = true
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return srcs
}

// textBlocks are the elements whose text keepsText looks for
var textBlocks = map[atom.Atom]bool{atom.P: true, atom.Li: true, atom.H1: true, atom.H2: true, atom.H3: true, atom.H4: true,
	atom.H5: true, atom.H6: true, atom.Pre: true, atom.Blockquote: true, atom.Figcaption: true, atom.Td: true, atom.Th: true,
	atom.Dt: true, atom.Dd: true}

// inlineElements are the elements keepsText reads as part of a run of text
var inlineElements = map[atom.Atom]bool{atom.A: true, atom.Abbr: true, atom.B: true, atom.Bdi: true, atom.Bdo: true,
	atom.Br: true, atom.Cite: true, atom.Code: true, atom.Data: true, atom.Del: true, atom.Dfn: true, atom.Em: true,
	atom.I: true, atom.Img: true, atom.Ins: true, atom.Kbd: true, atom.Label: true, atom.Mark: true, atom.Picture: true,
	atom.Q: true, atom.S: true, atom.Samp: true, atom.Small: true, atom.Span: true, atom.Strong: true, atom.Sub: true,
	atom.Sup: true, atom.Time: true, atom.U: true, atom.Var: true, atom.Wbr: true}

// keepsText reports whether the html fragment article holds the text of every paragraph, list item, heading and
// other block of the fragment plain, and every run of text and inline elements outside those blocks, as whole words,
// with runs of whitespace taken as one space
func keepsText(article, plain string) bool {
	have := " " + strings.Join(strings.Fields(htmlText(article)), " ") + " "
	doc, err := html.Parse(strings.NewReader(plain))
	if err != nil {
		return false
	}
	holds := func(text string) bool {
		text = strings.Join(strings.Fields(text), " ")
		return text == "" || strings.Contains(have, " "+text+" ")
	}
	var walk func(*html.Node) bool
	walk = func(n *html.Node) bool {
		var run strings.Builder
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			switch {
			case c.Type == html.TextNode, c.Type == html.ElementNode && inlineElements[c.DataAtom] && !hasBlock(c):
				if err := html.Render(&run, c); err != nil {
					return false
				}
				continue
			case c.Type == html.ElementNode && textBlocks[c.DataAtom]:
				var b strings.Builder
				if html.Render(&b, c) != nil || !holds(htmlText(b.String())) {
					return false
				}
			default:
				if !walk(c) {
					return false
				}
			}
			if !holds(htmlText(run.String())) {
				return false
			}
			run.Reset()
		}
		return holds(htmlText(run.String()))
	}
	return walk(doc)
}

// hasBlock reports whether n holds an element that is not inline, as inlineElements tells
func hasBlock(n *html.Node) bool {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode && (!inlineElements[c.DataAtom] || hasBlock(c)) {
			return true
		}
	}
	return false
}

// attrValue returns the value of n's attribute key, or "" when n has none
func attrValue(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

// hasPicture reports whether n holds a picture, as isPicture tells
func hasPicture(n *html.Node) bool {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if isPicture(c) || hasPicture(c) {
			return true
		}
	}
	return false
}

// isPicture reports whether n is an img element with a source that does not look like an icon, as isIcon tells
func isPicture(n *html.Node) bool {
	return n.Type == html.ElementNode && n.DataAtom == atom.Img && pictureSource(n) != "" && !isIcon(n)
}

// hasFigurePicture reports whether n holds a figure element with a picture in it, as hasPicture tells, outside its
// caption, where a chart sits and the avatar of a quote does not
func hasFigurePicture(n *html.Node) bool {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type != html.ElementNode {
			continue
		}
		if c.DataAtom == atom.Figure {
			for fc := c.FirstChild; fc != nil; fc = fc.NextSibling {
				if fc.DataAtom != atom.Figcaption && (isPicture(fc) || hasPicture(fc)) {
					return true
				}
			}
		}
		if hasFigurePicture(c) {
			return true
		}
	}
	return false
}

// isHidden reports whether element n is hidden: it has the hidden attribute, aria-hidden="true" or an inline style
// with display:none or visibility:hidden
func isHidden(n *html.Node) bool {
	for _, a := range n.Attr {
		if a.Key == hiddenAttr || (a.Key == ariaHidden && a.Val == "true") || hidingStyle(a) {
			return true
		}
	}
	return false
}

// captionFormatting are the inline elements liftCaptionLinks unwraps
var captionFormatting = map[atom.Atom]bool{atom.Em: true, atom.I: true, atom.Strong: true, atom.B: true, atom.Span: true,
	atom.Small: true, atom.Cite: true}

// liftCaptionLinks replaces each shown inline formatting element in a figure caption in n that holds a link and is
// not a share control, such as an em around a source credit, with what it holds, and reports whether there was one.
// readeck does not count the text of a link right in a figure caption as link text, but it does count a link inside
// formatting, and a figure whose caption is mostly such a link is deleted with its picture. the formatting of that
// caption is lost
func liftCaptionLinks(n *html.Node) bool {
	changed := false
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode && c.DataAtom == atom.Figcaption {
			changed = liftLinks(c) || changed
		} else {
			changed = liftCaptionLinks(c) || changed
		}
	}
	return changed
}

// liftLinks does what liftCaptionLinks describes in one caption
func liftLinks(caption *html.Node) bool {
	changed := false
	for c := caption.FirstChild; c != nil; {
		next := c.NextSibling
		if c.Type == html.ElementNode && captionFormatting[c.DataAtom] && !isHidden(c) && !isShareControl(c) && hasLink(c) {
			if c.FirstChild != nil {
				next = c.FirstChild
			}
			for gc := c.FirstChild; gc != nil; gc = c.FirstChild {
				c.RemoveChild(gc)
				caption.InsertBefore(gc, c)
			}
			caption.RemoveChild(c)
			changed = true
		}
		c = next
	}
	return changed
}

// reShareControl matches the class or id of a share control, as readeck does to remove short ones
var reShareControl = regexp.MustCompile(`(?i)(\b|_)(share|sharedaddy)(\b|_)`)

// isShareControl reports whether element n is marked as a share control by its class or id
func isShareControl(n *html.Node) bool {
	return reShareControl.MatchString(attrValue(n, "class") + " " + attrValue(n, "id"))
}

// hasLink reports whether n holds an a element
func hasLink(n *html.Node) bool {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode && (c.DataAtom == atom.A || hasLink(c)) {
			return true
		}
	}
	return false
}

// hasMedia reports whether n holds a video, audio or iframe element
func hasMedia(n *html.Node) bool {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode && (c.DataAtom == atom.Video || c.DataAtom == atom.Audio || c.DataAtom == atom.Iframe || hasMedia(c)) {
			return true
		}
	}
	return false
}

// hasText reports whether n holds text
func hasText(n *html.Node) bool {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.TextNode && strings.TrimSpace(c.Data) != "" {
			return true
		}
		if c.Type == html.ElementNode && !skippedElements[c.DataAtom] && hasText(c) {
			return true
		}
	}
	return false
}

// ariaHidden is the attribute that hides an element from screen readers, and from readeck
const ariaHidden = "aria-hidden"

// hiddenAttr is the attribute that hides an element
const hiddenAttr = "hidden"

// hiddenStyle matches an inline style that hides its element
var hiddenStyle = regexp.MustCompile(`(?i)display\s*:\s*none|visibility\s*:\s*hidden`)

// hidingStyle reports whether a is an inline style that hides its element
func hidingStyle(a html.Attribute) bool {
	return a.Key == "style" && hiddenStyle.MatchString(a.Val)
}

// showHidden removes what hides n and every element in it from readeck, with removeHiding
func showHidden(n *html.Node) {
	if n.Type == html.ElementNode {
		removeHiding(n)
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		showHidden(c)
	}
}

// removeHiding removes what hides element n from readeck: the hidden and aria-hidden attributes, and an inline style
// with display:none or visibility:hidden. readeck drops styles from its article, so the whole style goes
func removeHiding(n *html.Node) {
	attrs := n.Attr[:0]
	for _, a := range n.Attr {
		if a.Key == hiddenAttr || a.Key == ariaHidden || hidingStyle(a) {
			continue
		}
		attrs = append(attrs, a)
	}
	n.Attr = attrs
}

// readeckArticle returns the html of the article readeck finds in body, the length of its text without what
// keepPictures adds, and false when it finds none, as on a page with no text. the page is prepared with
// prepareForReadeck, then with each of prepare, such as showHidden for a page that keeps its article hidden until a
// script shows it, and last with keepPictures. when keepPictures changes the page, readeck parses it without that
// change as well, and that article is kept unless the other has every picture and every piece of text it has. a
// page on which the plain parse finds nothing keeps that answer, so it goes on to the hidden-element pass and to
// mediaOnly as before:
// readeck can delete what holds the pictures it gets back, and the pictures already shown with them
func readeckArticle(body, pageURL string, prepare ...func(*html.Node)) (article string, plainLen int, ok bool) {
	prepare = slices.Concat([]func(*html.Node){dropClosedDialogs, prepareForReadeck}, prepare)
	changed := false
	article, ok = parseWithReadeck(body, pageURL, slices.Concat(prepare, []func(*html.Node){
		func(doc *html.Node) { changed = keepPictures(doc) }}))
	if !changed {
		return article, textLen(article), ok
	}
	plain, plainOK := parseWithReadeck(body, pageURL, prepare)
	if plainOK {
		plainLen = textLen(plain)
	}
	if ok && plainOK && keepsPictures(article, plain) && keepsText(article, plain) {
		return article, plainLen, true
	}
	return plain, plainLen, plainOK
}

// parseWithReadeck returns the html of the article readeck finds in body, prepared with each of prepare, and false
// when it finds none. body is already utf-8, so it is parsed here, which keeps readeck from guessing the charset
// again; relative links, srcset and poster included, are resolved against pageURL. the footnotes of a Substack post
// are taken out of the page, to be added back by appendSubstackFootnotes
func parseWithReadeck(body, pageURL string, prepare []func(*html.Node)) (string, bool) {
	doc, err := html.Parse(strings.NewReader(body))
	if err != nil {
		return "", false
	}
	root := goquery.NewDocumentFromNode(doc).Selection
	keepDigestTitles(root)
	removeSubscriptionPrompts(root)
	prints := markVariants(root)
	for _, p := range prepare {
		p(doc)
	}
	if strings.Contains(body, substackFootnoteMarker) {
		goquery.NewDocumentFromNode(doc).Find(substackFootnoteSelector).Remove()
	}
	base, err := url.Parse(pageURL)
	if err != nil {
		base = nil
	}
	parser := readeck.NewParser()
	parser.AllowedVideoRegex = reAnyEmbed
	art, err := parser.ParseDocument(doc, base)
	if err != nil || art.Node == nil {
		return "", false
	}
	if len(prints) > 0 {
		resolveVariants(goquery.NewDocumentFromNode(art.Node).Selection, prints)
	}
	var b strings.Builder
	if err := art.RenderHTML(&b); err != nil {
		return "", false
	}
	return b.String(), true
}

// mediaOnly returns the html of the page's article element, or else its body, without scripts and styles, when it
// holds a picture, video or embed, and an empty string otherwise; icons drawn as svg do not count. it is for a page
// on which readeck finds no text, such as a photo post, and leaves it to readeck to judge the text. srcset and
// poster addresses are resolved against pageURL, as readeck does for its articles; normalizeLinks resolves the rest
func mediaOnly(body, pageURL string) string {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(body))
	if err != nil {
		return ""
	}
	sel := doc.Find("article").First()
	if sel.Length() == 0 {
		sel = doc.Find("body")
	}
	collapseVariants(sel)
	sel.Find("script,style,noscript,template").Remove()
	if sel.Find("img, picture, video, audio, iframe, embed, object").Length() == 0 {
		return ""
	}
	if base, perr := url.Parse(pageURL); perr == nil {
		sel.Find("[srcset]").Each(func(_ int, s *goquery.Selection) {
			s.SetAttr("srcset", resolveSrcset(base, s.AttrOr("srcset", "")))
		})
		sel.Find("[poster]").Each(func(_ int, s *goquery.Selection) {
			poster := strings.TrimSpace(s.AttrOr(attrPoster, ""))
			if poster == "" {
				return
			}
			if u, uerr := base.Parse(poster); uerr == nil {
				s.SetAttr(attrPoster, u.String())
			}
		})
	}
	h, err := sel.Html()
	if err != nil {
		return ""
	}
	return "<div>" + h + "</div>"
}

// resolveSrcset returns srcset with the address of each candidate resolved against base. an address runs to the
// next whitespace and may hold commas; a comma at its end separates it from the next candidate
func resolveSrcset(base *url.URL, srcset string) string {
	return mapSrcset(srcset, func(addr string) string {
		if u, err := base.Parse(addr); err == nil {
			return u.String()
		}
		return addr
	})
}

// mapSrcset applies fn to every address of a srcset value and keeps the descriptors. an address runs to the next
// whitespace and may hold commas, as in a resize URL such as /w=1,q=2/a.jpg 640w
func mapSrcset(srcset string, fn func(addr string) string) string {
	var out []string
	rest := srcset
	for {
		rest = strings.TrimLeft(rest, " \t\n\r\f,")
		if rest == "" {
			break
		}
		end := strings.IndexAny(rest, " \t\n\r\f")
		if end < 0 {
			end = len(rest)
		}
		addr, descriptor := rest[:end], ""
		rest = rest[end:]
		if trimmed := strings.TrimRight(addr, ","); trimmed != addr {
			addr = trimmed
		} else if comma := strings.IndexByte(rest, ','); comma >= 0 {
			descriptor, rest = strings.TrimSpace(rest[:comma]), rest[comma+1:]
		} else {
			descriptor, rest = strings.TrimSpace(rest), ""
		}
		out = append(out, strings.TrimSpace(fn(addr)+" "+descriptor))
	}
	return strings.Join(out, ", ")
}

// names of what read an article, as Response.Parser gives them: a site's code, with the site's name after the
// prefix, a rule's selector, readeck on the page as it is or with its hidden elements shown, or nothing, when the
// page holds only pictures, video or embeds
const (
	parserSite          = "site:"
	parserRule          = "rule"
	parserReadeck       = "readeck"
	parserReadeckHidden = "readeck-hidden"
	parserMediaOnly     = "media-only"
)

// getContent is readContent without the parser name
func (f *UReadability) getContent(_ context.Context, body, pageURL string, rule *datastore.Rule) (content, rich string) {
	content, rich, _ = f.readContent(body, pageURL, rule)
	return content, rich
}

// readContent extracts the article from body with the rule's selector, and with the general parser when there is
// no selector or it finds nothing, and returns what read it, one of the parser names
func (f *UReadability) readContent(body, pageURL string, rule *datastore.Rule) (content, rich, parser string) {
	// general parser
	genParser := func(body, pageURL string) (content, rich, parser string) {
		page, anchors := hideSubstackFootnoteAnchors(body)
		parser = parserReadeck
		article, size, ok := readeckArticle(page, pageURL)
		if !ok || size < minReadeckText {
			// readeck found nothing, or so little text that the article may be hidden on the page until a script
			// shows it: the page is parsed again with its hidden elements shown, and the longer text wins
			log.Printf("[DEBUG] little or no article found in %s by readeck, parsing it with hidden elements shown", pageURL)
			if shown, shownSize, sok := readeckArticle(page, pageURL, showHidden); sok && (!ok || shownSize > size) {
				article, ok, parser = shown, true, parserReadeckHidden
			}
		}
		if !ok {
			// readeck finds no article only on a page where it finds no text; pictures or video on it are kept as rich
			log.Printf("[DEBUG] no article found in %s", pageURL)
			return "", mediaOnly(body, pageURL), parserMediaOnly
		}
		// the footnotes of a Substack post go to rich only, as the text of the article does not include them
		article = restoreSubstackFootnoteAnchors(article, anchors)
		return article, appendReferencedNotes(body, appendSubstackFootnotes(body, article)), parser
	}

	// custom rules parser
	customParser := func(body, reqURL string, rule datastore.Rule) (content, rich string, err error) {
		log.Printf("[DEBUG] custom extractor for %s", reqURL)
		res, err := extractWithSelector(body, rule.Content, rule.Excludes)
		if err != nil {
			return "", "", err
		}
		if !hasArticle(res) {
			return "", "", fmt.Errorf("nothing extracted from %s, rule=%v", reqURL, rule)
		}
		log.Printf("[INFO] custom rule processed for %s", reqURL)
		return res, res, nil
	}

	// a rule with no selector only routes the page through Cloudflare, and the general parser reads it
	if hasSelector(rule) {
		log.Printf("[DEBUG] custom rule provided for %s: %v", pageURL, rule)
		content, rich, err := customParser(body, pageURL, *rule)
		if err == nil {
			return content, rich, parserRule
		}
		log.Printf("[WARN] custom extractor failed for %s, error=%v", pageURL, err) // back to general parser
	}

	return genParser(body, pageURL)
}

// makes all links absolute and returns all found links
func (f *UReadability) normalizeLinks(data string, baseURL *url.URL) (result string, links []string) {
	absoluteLink := func(link string) (absLink string, changed bool) {
		if r, err := baseURL.Parse(link); err == nil {
			return r.String(), r.String() != link
		}
		return "", false
	}

	result = data
	matches := reLinks.FindAllStringSubmatch(data, -1)
	normalizedCount := 0
	for _, m := range matches {
		srcLink := m[len(m)-1] // link in last element of the group
		dstLink := srcLink
		if absLink, changed := absoluteLink(srcLink); changed {
			dstLink = absLink
			srcLink = fmt.Sprintf("%q", srcLink)
			absLink = fmt.Sprintf("%q", absLink)
			result = strings.ReplaceAll(result, srcLink, absLink)
			log.Printf("[DEBUG] normalized %s -> %s", srcLink, dstLink)
			normalizedCount++
		}
		links = append(links, dstLink)
	}
	log.Printf("[DEBUG] normalized %d links", normalizedCount)
	return result, links
}

// names of attributes read in more than one place
const (
	attrClass   = "class"
	attrHref    = "href"
	attrDataSrc = "data-src"
	attrPoster  = "poster"
)

// unclassHeading takes the class off heading n and off each element around it that holds nothing else, such as
// vc.ru's figure.block-wrapper--header: readeck deletes the wrapper for its class as it would the heading
func unclassHeading(n *html.Node) {
	noClass := func(a html.Attribute) bool { return a.Key == attrClass }
	n.Attr = slices.DeleteFunc(n.Attr, noClass)
	for c, p := n, n.Parent; p != nil && p.Type == html.ElementNode && p.DataAtom != atom.Body && onlyChild(p, c); c, p = p, p.Parent {
		p.Attr = slices.DeleteFunc(p.Attr, noClass)
	}
}

// onlyChild reports whether c is all p holds, apart from whitespace and comments
func onlyChild(p, c *html.Node) bool {
	for k := p.FirstChild; k != nil; k = k.NextSibling {
		if k == c || k.Type == html.CommentNode || k.Type == html.TextNode && strings.TrimSpace(k.Data) == "" {
			continue
		}
		return false
	}
	return true
}

// isHeading reports whether n is a section heading, h1 to h6
func isHeading(n *html.Node) bool {
	switch n.DataAtom {
	case atom.H1, atom.H2, atom.H3, atom.H4, atom.H5, atom.H6:
		return true
	}
	return false
}

// dropClosedDialogs removes each dialog element without the open attribute that holds no picture or video: a
// browser shows none of them until a script opens one, as a help or sign-in box, and readeck would score their
// text with the article's. a closed dialog with pictures, as a lightbox, stays, since it can hold the only copy
func dropClosedDialogs(doc *html.Node) {
	goquery.NewDocumentFromNode(doc).Find("dialog:not([open])").FilterFunction(func(_ int, s *goquery.Selection) bool {
		return s.Find("img,picture,video,audio,iframe,embed,object").Length() == 0
	}).Remove()
}
