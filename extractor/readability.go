// Package extractor uses readeck/go-readability and local rules to get articles
package extractor

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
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

	OpenAI           OpenAIClient // enables GenerateSummary when set
	OpenAIModel      string       // defaults to DefaultOpenAIModel
	SummaryPrompt    string       // defaults to DefaultSummaryPrompt
	MaxContentLength int          // max characters of article text sent for summarizing, 0 for no limit
	Summaries        Summaries    // optional summary cache

	defaultRetrieverOnce sync.Once
	defaultRetriever     Retriever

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

// pickRetriever decides which retriever should fetch the given URL based on routing config and an
// optional pre-resolved rule. Falls back to the default retriever unless CFRetriever is set AND
// either CFRouteAll is true or the rule explicitly asks for Cloudflare.
func (f *UReadability) pickRetriever(rule *datastore.Rule) Retriever {
	if f.CFRetriever == nil {
		return f.retriever()
	}
	if f.CFRouteAll {
		return f.CFRetriever
	}
	if rule != nil && rule.UseCloudflare {
		return f.CFRetriever
	}
	return f.retriever()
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
	AllImages   []string `json:"images"`
	AllLinks    []string `json:"links"`
	ContentType string   `json:"type"`
	Charset     string   `json:"charset"`
}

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

	rb, body, err := f.fetch(ctx, reqURL, rule)
	if err != nil {
		return nil, err
	}
	return f.parse(ctx, reqURL, body, rb, rule)
}

// fetch retrieves the page and converts it to utf8, returning a Response with the final URL, content type and charset set
func (f *UReadability) fetch(ctx context.Context, reqURL string, rule *datastore.Rule) (rb *Response, body string, err error) {
	result, err := f.pickRetriever(rule).Retrieve(ctx, reqURL)
	if err != nil {
		return nil, "", err
	}
	rb = &Response{URL: result.URL}
	rb.ContentType, rb.Charset, body = f.toUtf8(result.Body, result.Header)
	return rb, body, nil
}

// parse extracts the article from the fetched body into rb, using the rule when it is given
func (f *UReadability) parse(ctx context.Context, reqURL, body string, rb *Response, rule *datastore.Rule) (*Response, error) {
	rb.Content, rb.Rich = f.getContent(ctx, body, rb.URL, rule)

	dbody, err := goquery.NewDocumentFromReader(strings.NewReader(body))
	if err != nil {
		return nil, err
	}

	rb.Title = dbody.Find("title").First().Text()

	finalURL, err := url.Parse(rb.URL)
	if err != nil {
		return nil, fmt.Errorf("parse final URL %q: %w", rb.URL, err)
	}
	rb.Domain = finalURL.Host

	// readeck has already dropped a heading that repeats the title; taking the title out again would cut it from
	// the body, so it is taken out only of what the other parsers give
	title := rb.Title
	if strings.HasPrefix(rb.Rich, readeckWrapper) {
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
	if rb.Image == "" {
		rb.Image = metaImage(dbody, finalURL)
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
			attr = "href"
		}
		for _, node := range doc.Find(sel).EachIter() {
			val := strings.TrimSpace(node.AttrOr(attr, ""))
			if val == "" {
				continue
			}
			u, err := base.Parse(val)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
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

	var parts []string
	kept.Each(func(_ int, s *goquery.Selection) {
		if h, err := s.Html(); err == nil && h != "" {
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
// paragraphs and divs, and keeps figures
func prepareForReadeck(n *html.Node) {
	if n.Type == html.ElementNode {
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

// hiddenStyle matches an inline style that hides its element
var hiddenStyle = regexp.MustCompile(`(?i)display\s*:\s*none|visibility\s*:\s*hidden`)

// showHidden removes what hides an element from readeck: the hidden and aria-hidden attributes, and an inline style
// with display:none or visibility:hidden. readeck drops styles from its article, so the whole style goes
func showHidden(n *html.Node) {
	if n.Type == html.ElementNode {
		attrs := n.Attr[:0]
		for _, a := range n.Attr {
			if a.Key == "hidden" || a.Key == ariaHidden || (a.Key == "style" && hiddenStyle.MatchString(a.Val)) {
				continue
			}
			attrs = append(attrs, a)
		}
		n.Attr = attrs
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		showHidden(c)
	}
}

// readeckArticle returns the html of the article readeck finds in body, and false when it finds none, as on a
// page with no text. body is already utf-8, so it is parsed here, which keeps readeck from guessing the charset
// again; relative links, srcset and poster included, are resolved against pageURL. the page is prepared with
// prepareForReadeck and then with each of prepare, such as showHidden for a page that keeps its article hidden
// until a script shows it. the footnotes of a Substack post are taken out of the page, to be added back by
// appendSubstackFootnotes
func readeckArticle(body, pageURL string, prepare ...func(*html.Node)) (string, bool) {
	doc, err := html.Parse(strings.NewReader(body))
	if err != nil {
		return "", false
	}
	prepareForReadeck(doc)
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
	sel.Find("script,style,noscript,template").Remove()
	if sel.Find("img, picture, video, audio, iframe, embed, object").Length() == 0 {
		return ""
	}
	if base, perr := url.Parse(pageURL); perr == nil {
		sel.Find("[srcset]").Each(func(_ int, s *goquery.Selection) {
			s.SetAttr("srcset", resolveSrcset(base, s.AttrOr("srcset", "")))
		})
		sel.Find("[poster]").Each(func(_ int, s *goquery.Selection) {
			poster := strings.TrimSpace(s.AttrOr("poster", ""))
			if poster == "" {
				return
			}
			if u, uerr := base.Parse(poster); uerr == nil {
				s.SetAttr("poster", u.String())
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
		if u, err := base.Parse(addr); err == nil {
			addr = u.String()
		}
		out = append(out, strings.TrimSpace(addr+" "+descriptor))
	}
	return strings.Join(out, ", ")
}

// getContent retrieves the article from raw body string: content is the html the caller turns into the article
// text with getText, once; rich is the html returned in the response. pageURL is the page's address after
// redirects, which the general parser resolves relative links against.
// if rule is provided, it tries the custom rule first and falls back to the general parser on failure.
// rule lookup for a given URL is done upstream in extractWithRules.
func (f *UReadability) getContent(_ context.Context, body, pageURL string, rule *datastore.Rule) (content, rich string) {
	// general parser
	genParser := func(body, pageURL string) (content, rich string) {
		page, anchors := hideSubstackFootnoteAnchors(body)
		article, ok := readeckArticle(page, pageURL)
		if !ok || textLen(article) < minReadeckText {
			// readeck found nothing, or so little text that the article may be hidden on the page until a script
			// shows it: the page is parsed again with its hidden elements shown, and the longer text wins
			log.Printf("[DEBUG] little or no article found in %s by readeck, parsing it with hidden elements shown", pageURL)
			if shown, sok := readeckArticle(page, pageURL, showHidden); sok && (!ok || textLen(shown) > textLen(article)) {
				article, ok = shown, true
			}
		}
		if !ok {
			// readeck finds no article only on a page where it finds no text; pictures or video on it are kept as rich
			log.Printf("[DEBUG] no article found in %s", pageURL)
			return "", mediaOnly(body, pageURL)
		}
		// the footnotes of a Substack post go to rich only, as the text of the article does not include them
		article = restoreSubstackFootnoteAnchors(article, anchors)
		return article, appendSubstackFootnotes(body, article)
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

	if rule != nil {
		log.Printf("[DEBUG] custom rule provided for %s: %v", pageURL, rule)
		content, rich, err := customParser(body, pageURL, *rule)
		if err == nil {
			return content, rich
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
