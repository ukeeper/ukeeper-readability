package extractor

import (
	"fmt"
	"html"
	"net/url"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"

	"github.com/ukeeper/ukeeper-readability/datastore"
)

// articleMaker is code that turns a page readeck cannot read, such as a discussion of nested comments, into an
// article. a rule with a selector for the page still decides how the page is read
type articleMaker interface {
	// name is the name of the site or the software in Response.Parser and the log, as "reddit"
	name() string
	// article turns the fetched page into a page holding a <title>, the date in a meta tag (publishedTag) when the
	// site gives one, and one <article>; finalURL is the address the article's links resolve against, pageURL unless
	// the page names a better one. ok is false when the page is not one article can read, and the page is then
	// parsed as any other
	article(body, pageURL string) (page, finalURL string, ok bool)
}

// site is a website with code of its own, known by the address of the page
type site interface {
	articleMaker
	// owns reports whether the host is the site's, whatever page of it the URL names
	owns(host string) bool
	// match reports whether the URL is a page the site's code reads
	match(pageURL string) bool
	// fetchURL is the address the page is fetched from, such as the host whose layout article reads
	fetchURL(pageURL string) string
	// browser reports whether the site's pages are always fetched through CFRetriever when it is set
	browser() bool
}

// sites are the websites with code of their own
var sites = []site{reddit{}, hackerNews{}}

// siteFor is the site the URL belongs to, nil for any other page
func siteFor(pageURL string) site {
	for _, s := range sites {
		if s.match(pageURL) {
			return s
		}
	}
	return nil
}

// makerFor is the code that reads the page: that of the site of its final URL, else of the site it was requested from,
// else that of the software the page is made with; nil for any other page
func makerFor(finalURL string, requested site, body string) articleMaker {
	if s := siteFor(finalURL); s != nil {
		return s
	}
	if requested != nil {
		return requested
	}
	if forum := (discourse{}); forum.reads(body) {
		return forum
	}
	return nil
}

// siteOwning is the site that owns the URL's host, nil for any other host
func siteOwning(pageURL string) site {
	u, err := url.Parse(pageURL)
	if err != nil {
		return nil
	}
	host := strings.ToLower(u.Hostname())
	for _, s := range sites {
		if s.owns(host) {
			return s
		}
	}
	return nil
}

// siteArticleRule reads the article a site makes; parse leaves the title in its text, since the article does not
// repeat the title. an article element inside it, as in the preview of a link, is part of it
var siteArticleRule = &datastore.Rule{Enabled: true, Content: "body > article"}

// hasSelector reports whether the rule says how to read the page with a selector of its own
func hasSelector(rule *datastore.Rule) bool {
	return rule != nil && strings.TrimSpace(rule.Content) != ""
}

// comment is one comment of a discussion, with the replies to it
type comment struct {
	head    string // the line above the text, such as the author and the date
	text    string // html of the comment's text, empty for a deleted comment
	replies []comment
}

// maxCommentDepth is how many quotes deep replies nest; a deeper reply stays at this depth, after the one it answers,
// so a long chain of replies keeps the width of a Kindle page
const maxCommentDepth = 8

// renderComments is the html of comments: each in a div, its head in bold, its text, and its replies nested in a
// blockquote under it, at most maxCommentDepth deep. a comment without text keeps only its replies, and one without
// either is left out
func renderComments(comments []comment) string {
	return renderCommentLevel(comments, 0)
}

// renderCommentLevel is renderComments for comments inside depth blockquotes; at maxCommentDepth each comment's
// replies follow it at the same depth, in the order they are read
func renderCommentLevel(comments []comment, depth int) string {
	var b strings.Builder
	for _, c := range comments {
		var replies string
		flat := depth >= maxCommentDepth
		if flat {
			replies = renderCommentLevel(c.replies, depth)
		} else {
			replies = renderCommentLevel(c.replies, depth+1)
		}
		if strings.TrimSpace(c.text) == "" && replies == "" {
			continue
		}
		switch {
		case c.text != "":
			fmt.Fprintf(&b, "<div><p><b>%s</b></p>%s", html.EscapeString(c.head), c.text)
		case flat:
			_, _ = b.WriteString(replies) // no text, at the deepest level: only its replies, in its place
			continue
		default:
			_, _ = b.WriteString("<div>")
		}
		switch {
		case replies == "":
			_, _ = b.WriteString("</div>")
		case flat:
			_, _ = b.WriteString("</div>" + replies)
		default:
			fmt.Fprintf(&b, "<blockquote>%s</blockquote></div>", replies)
		}
	}
	return b.String()
}

// cleanFragment is the inner html of a post or comment text without scripts, styles, icons and buttons, with a
// site's own web components (custom elements, whose names hold a dash) replaced by what they hold, and with only
// the attributes text needs; classes, styles, sizes and data attributes are page layout, not text. a link a site
// made of a bare address leaves the punctuation after the address out of the link (trimAutolink)
func cleanFragment(s *goquery.Selection) string {
	s = s.Clone()
	s.Find("script, style, noscript, template, svg, button").Remove()
	s.Find("*").Each(func(_ int, el *goquery.Selection) {
		if strings.Contains(goquery.NodeName(el), "-") {
			el.ReplaceWithSelection(el.Contents())
			return
		}
		n := el.Get(0)
		kept := n.Attr[:0]
		for _, a := range n.Attr {
			if keptTextAttrs[a.Key] {
				kept = append(kept, a)
			}
		}
		n.Attr = kept
	})
	s.Find("a[href]").Each(func(_ int, a *goquery.Selection) { trimAutolink(a) })
	h, err := s.Html()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(h)
}

// trimAutolink moves the punctuation that ends a bare address out of the link a site made of it: Reddit links
// "[https://example.com/a/]" with the closing bracket inside the link. a link whose text is its absolute http or
// https address loses a trailing ".", ",", ";", ":", "!" or "?", and a ")" or "]" its address does not open, from
// its address and its text alike, and that punctuation follows it as text. a link with text of its own keeps
// the address its author gave
func trimAutolink(a *goquery.Selection) {
	href := a.AttrOr("href", "")
	if a.Children().Length() > 0 || a.Text() != href {
		return
	}
	link, tail := splitURLTail(href)
	if tail == "" {
		return
	}
	if u, err := url.Parse(link); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return
	}
	a.SetAttr("href", link)
	a.SetText(link)
	a.AfterHtml(html.EscapeString(tail))
}

// splitURLTail splits an address into the address and the punctuation that ends the sentence around it: trailing
// ".", ",", ";", ":", "!" and "?", and a ")" or "]" with no opening one left before it in the address
func splitURLTail(s string) (link, tail string) {
	end := len(s)
	for ; end > 0; end-- {
		head := s[:end]
		switch c := head[end-1]; {
		case strings.IndexByte(".,;:!?", c) >= 0:
		case c == ')' && strings.Count(head, "(") < strings.Count(head, ")"):
		case c == ']' && strings.Count(head, "[") < strings.Count(head, "]"):
		default:
			return head, s[end:]
		}
	}
	return "", s
}

// keptTextAttrs are the attributes cleanFragment keeps
var keptTextAttrs = func() map[string]bool {
	m := map[string]bool{}
	for a := range strings.FieldsSeq("href src alt title colspan rowspan start reversed") {
		m[a] = true
	}
	return m
}()

// publishedTag is the meta tag that says when the item was posted, for the head of articlePage, empty for no time
func publishedTag(posted time.Time) string {
	if posted.IsZero() {
		return ""
	}
	return `<meta property="` + metaPublished + `" content="` + posted.UTC().Format(time.RFC3339) + `"/>`
}

// articlePage is a page with the title, the meta tags of head, which hold the page's own pictures, and the article
func articlePage(title, head, article string) string {
	return fmt.Sprintf("<html><head><title>%s</title>%s</head><body>%s</body></html>", html.EscapeString(title), head, article)
}
