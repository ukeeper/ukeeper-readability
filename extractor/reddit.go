package extractor

import (
	"fmt"
	"html"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"
)

// Reddit refuses server addresses for its pages, old.reddit.com and its JSON alike, and its API needs an approved
// app, so Reddit pages are always fetched through CFRetriever when it is set, whatever the rules say. the page a
// browser gets is a shreddit page of web components, which readeck cannot read, so redditArticle turns it into
// an article: the post, then its comments as the page shows them

// redditDomain is Reddit's own domain; its subdomains are Reddit too
const redditDomain = "reddit.com"

// isRedditURL reports whether the URL is on reddit.com, one of its subdomains, or a redd.it or v.redd.it short
// link, which lead to a post page
func isRedditURL(pageURL string) bool {
	u, err := url.Parse(pageURL)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == redditDomain || strings.HasSuffix(host, "."+redditDomain) || isRedditShortHost(host)
}

// isRedditShortHost reports whether host serves Reddit's short links to post pages, redd.it and v.redd.it
func isRedditShortHost(host string) bool {
	return host == "redd.it" || host == "v.redd.it"
}

// isRedditShortLink reports whether the URL is a redd.it or v.redd.it short link, whose host does not serve the
// Reddit paths of the article's relative links, so the article takes the post's own address
func isRedditShortLink(pageURL string) bool {
	u, err := url.Parse(pageURL)
	return err == nil && isRedditShortHost(strings.ToLower(u.Hostname()))
}

// redditPageURL moves a Reddit URL on old, mobile or other alternative hosts to www.reddit.com, the host whose
// pages redditArticle reads. other URLs, including redd.it short links, are returned unchanged
func redditPageURL(pageURL string) string {
	u, err := url.Parse(pageURL)
	if err != nil {
		return pageURL
	}
	switch strings.ToLower(u.Hostname()) {
	case redditDomain, "old.reddit.com", "new.reddit.com", "np.reddit.com", "m.reddit.com", "i.reddit.com":
		u.Host = "www.reddit.com"
		return u.String()
	}
	return pageURL
}

// redditArticle turns a rendered Reddit post page into a page holding one <article>: a line with the community,
// the author, the date and the counts, the post's picture, video poster or link, its text, and the comments the
// page shows, each with its replies nested under it. the page keeps the post's og:image and twitter:image for the
// lead image. permalink is the post's own address, absolute, or empty when the page does not give it. ok is false
// when the page is not a post page: a listing, such as a community's front page, holds many posts and no comments
func redditArticle(body string) (page, permalink string, ok bool) {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(body))
	if err != nil {
		return "", "", false
	}
	post := redditPagePost(doc)
	if post == nil {
		return "", "", false
	}

	title := redditTitle(doc, post)
	var b strings.Builder
	_, _ = b.WriteString("<article>")
	if meta := redditPostMeta(post); meta != "" {
		fmt.Fprintf(&b, "<p>%s</p>", html.EscapeString(meta))
	}
	_, _ = b.WriteString(redditPostMedia(post))
	if text := post.Find(`[slot="text-body"] [property="schema:articleBody"]`).First(); text.Length() > 0 {
		_, _ = b.WriteString(redditFragment(text))
	} else if text := post.Find(`div[slot="text-body"]`).First(); text.Length() > 0 {
		_, _ = b.WriteString(redditFragment(text))
	}

	var comments strings.Builder
	doc.Find("shreddit-comment").Each(func(_ int, c *goquery.Selection) {
		if c.ParentsFiltered("shreddit-comment").Length() == 0 {
			_, _ = comments.WriteString(redditComment(c))
		}
	})
	if comments.Len() > 0 {
		_, _ = b.WriteString("<h2>Comments</h2>")
		_, _ = b.WriteString(comments.String())
	}
	_, _ = b.WriteString("</article>")

	var head strings.Builder
	doc.Find(`meta[property="og:image"], meta[name="twitter:image"]`).Each(func(_ int, m *goquery.Selection) {
		if h, err := goquery.OuterHtml(m); err == nil {
			_, _ = head.WriteString(h)
		}
	})
	if p := post.AttrOr("permalink", ""); p != "" {
		if u, err := url.Parse("https://www.reddit.com"); err == nil {
			if abs, err := u.Parse(p); err == nil {
				permalink = abs.String()
			}
		}
	}
	return fmt.Sprintf("<html><head><title>%s</title>%s</head><body>%s</body></html>", html.EscapeString(title), head.String(), b.String()),
		permalink, true
}

// redditPagePost is the post of a post page: the post Reddit marks as shown on its comments page, or the only post
// on a page that does not mark it. nil for a listing, which holds several posts
func redditPagePost(doc *goquery.Document) *goquery.Selection {
	posts := doc.Find("shreddit-post")
	marked := posts.FilterFunction(func(_ int, p *goquery.Selection) bool {
		return p.AttrOr("view-context", "") == "CommentsPage"
	})
	if marked.Length() > 0 {
		return marked.First()
	}
	if posts.Length() == 1 && posts.AttrOr("view-context", "") == "" {
		return posts
	}
	return nil
}

// redditTitle is the post title from the post's attribute, else its title heading, else the page title without
// the " : r/community" suffix
func redditTitle(doc *goquery.Document, post *goquery.Selection) string {
	if t := strings.TrimSpace(post.AttrOr("post-title", "")); t != "" {
		return t
	}
	if t := strings.TrimSpace(doc.Find(`h1[slot="title"]`).First().Text()); t != "" {
		return t
	}
	t := strings.TrimSpace(doc.Find("title").First().Text())
	if i := strings.LastIndex(t, " : r/"); i > 0 {
		t = strings.TrimSpace(t[:i])
	}
	return t
}

// redditPostMeta is the line above the post, such as "r/golang · u/someone · 4 Dec 2026 · 108 points · 48 comments",
// leaving out what the post does not carry
func redditPostMeta(post *goquery.Selection) string {
	var parts []string
	if sub := post.AttrOr("subreddit-prefixed-name", ""); sub != "" {
		parts = append(parts, sub)
	}
	if author := post.AttrOr("author", ""); author != "" {
		parts = append(parts, "u/"+author)
	}
	if ts, err := time.Parse("2006-01-02T15:04:05.999999-0700", post.AttrOr("created-timestamp", "")); err == nil {
		parts = append(parts, ts.UTC().Format("2 Jan 2006"))
	}
	if n, err := strconv.Atoi(post.AttrOr("score", "")); err == nil {
		parts = append(parts, plural(n, "point"))
	}
	if n, err := strconv.Atoi(post.AttrOr("comment-count", "")); err == nil {
		parts = append(parts, plural(n, "comment"))
	}
	return strings.Join(parts, " · ")
}

// redditPostMedia is the post's own picture, the pictures of a gallery, the poster of a video with a link to the
// post, or the link of a link post
func redditPostMedia(post *goquery.Selection) string {
	href := post.AttrOr("content-href", "")
	permalink := post.AttrOr("permalink", "")
	switch post.AttrOr("post-type", "") {
	case "image":
		if href != "" {
			return redditFigure(href)
		}
	case "gallery":
		var b strings.Builder
		post.Find("gallery-carousel img").Each(func(_ int, img *goquery.Selection) {
			if src := img.AttrOr("src", img.AttrOr("data-lazy-src", "")); src != "" {
				_, _ = b.WriteString(redditFigure(src))
			}
		})
		return b.String()
	case "link":
		if href != "" {
			return fmt.Sprintf(`<p><a href="%[1]s">%[1]s</a></p>`, html.EscapeString(href))
		}
	default: // text posts, videos and crossposts
	}
	// a video, or a crosspost of one: the player's poster, and a link to watch it on Reddit
	if player := post.Find("shreddit-player, shreddit-player-2").First(); player.Length() > 0 {
		var b strings.Builder
		if poster := player.AttrOr(attrPoster, ""); poster != "" {
			_, _ = b.WriteString(redditFigure(poster))
		}
		if permalink != "" {
			fmt.Fprintf(&b, `<p><a href="%s">Video on Reddit</a></p>`, html.EscapeString(permalink))
		}
		return b.String()
	}
	return ""
}

// redditFigure is a figure holding the picture at src
func redditFigure(src string) string {
	return `<figure><img src="` + html.EscapeString(src) + `" alt=""/></figure>`
}

// redditComment is one comment with its author and score, and its replies nested under it. a comment with no
// text, such as a deleted one, keeps only its replies, and so does a comment by AutoModerator, whose text is a
// community's boilerplate while the replies to it are people's
func redditComment(c *goquery.Selection) string {
	var replies strings.Builder
	c.Find("shreddit-comment").Each(func(_ int, r *goquery.Selection) {
		if r.ParentsFiltered("shreddit-comment").First().IsSelection(c) {
			_, _ = replies.WriteString(redditComment(r))
		}
	})

	var text string
	automod := strings.EqualFold(c.AttrOr("author", ""), "AutoModerator")
	c.Find(`div[slot="comment"]`).EachWithBreak(func(_ int, s *goquery.Selection) bool {
		if automod {
			return false
		}
		if s.ParentsFiltered("shreddit-comment").First().IsSelection(c) {
			text = redditFragment(s)
			return false
		}
		return true
	})
	if strings.TrimSpace(text) == "" && replies.Len() == 0 {
		return ""
	}

	var b strings.Builder
	_, _ = b.WriteString("<div>")
	if text != "" {
		head := "u/" + c.AttrOr("author", "[deleted]")
		if n, err := strconv.Atoi(c.AttrOr("score", "")); err == nil {
			head += " · " + plural(n, "point")
		}
		fmt.Fprintf(&b, "<p><b>%s</b></p>%s", html.EscapeString(head), text)
	}
	if replies.Len() > 0 {
		fmt.Fprintf(&b, "<blockquote>%s</blockquote>", replies.String())
	}
	_, _ = b.WriteString("</div>")
	return b.String()
}

// redditFragment is the inner html of a post or comment text without scripts, styles, icons and buttons, and with
// Reddit's own web components (custom elements, whose names hold a dash) replaced by what they hold
func redditFragment(s *goquery.Selection) string {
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
			if keptRedditAttrs[a.Key] {
				kept = append(kept, a)
			}
		}
		n.Attr = kept
	})
	h, err := s.Html()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(h)
}

// keptRedditAttrs are the attributes a post or comment text keeps; Reddit's classes, styles, sizes and data
// attributes are page layout, not text
var keptRedditAttrs = func() map[string]bool {
	m := map[string]bool{}
	for a := range strings.FieldsSeq("href src alt title colspan rowspan start reversed") {
		m[a] = true
	}
	return m
}()

// plural is the count with the noun, made plural with an "s" for any count but one
func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return strconv.Itoa(n) + " " + noun + "s"
}
