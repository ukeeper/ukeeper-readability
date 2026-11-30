// Package extractor uses mauidude/go-readability and local rules to get articles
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

	"github.com/PuerkitoBio/goquery"
	log "github.com/go-pkgz/lgr"
	"github.com/mauidude/go-readability"
	"go.mongodb.org/mongo-driver/v2/bson"
	"golang.org/x/net/html"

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
	var err error
	rb.Content, rb.Rich, err = f.getContent(ctx, body, reqURL, rule)
	if err != nil {
		log.Printf("[WARN] failed to parse %s, error=%v", reqURL, err)
		return nil, err
	}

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

	rb.Content = f.getText(rb.Content, rb.Title)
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

// getContent retrieves the article from raw body string: content is the html the caller turns into the article
// text with getText, once; rich is the html returned in the response.
// if rule is provided, it tries the custom rule first and falls back to the general parser on failure.
// rule lookup for a given URL is done upstream in extractWithRules.
func (f *UReadability) getContent(_ context.Context, body, reqURL string, rule *datastore.Rule) (content, rich string, err error) {
	// general parser
	genParser := func(body, _ string) (content, rich string, err error) {
		parsed, anchors := hideSubstackFootnoteAnchors(body)
		if len(anchors) > 0 {
			// the page with placeholders is parsed in one pass: the parser's retries, for a short article,
			// keep the references themselves, so a short article is parsed again from the page as it is
			hidden, herr := readability.NewDocument(parsed)
			if herr != nil {
				return "", "", herr
			}
			retryLength := hidden.RetryLength
			hidden.RetryLength = 0
			content, rich = hidden.ContentWithHTML()
			if len(strings.TrimSpace(content)) >= retryLength {
				return content, appendSubstackFootnotes(body, restoreSubstackFootnoteAnchors(rich, anchors)), nil
			}
		}
		doc, err := readability.NewDocument(body)
		if err != nil {
			return "", "", err
		}
		content, rich = doc.ContentWithHTML()
		return content, appendSubstackFootnotes(body, rich), nil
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
		log.Printf("[DEBUG] custom rule provided for %s: %v", reqURL, rule)
		if content, rich, err = customParser(body, reqURL, *rule); err == nil {
			return content, rich, nil
		}
		log.Printf("[WARN] custom extractor failed for %s, error=%v", reqURL, err) // back to general parser
	}

	return genParser(body, reqURL)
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
