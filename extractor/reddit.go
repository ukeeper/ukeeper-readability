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

// reddit is the site of Reddit's pages
type reddit struct{}

func (reddit) name() string                   { return "reddit" }
func (reddit) owns(host string) bool          { return isRedditHost(host) }
func (reddit) match(pageURL string) bool      { return isRedditURL(pageURL) }
func (reddit) fetchURL(pageURL string) string { return redditPageURL(pageURL) }
func (reddit) browser() bool                  { return true }

// article is the article redditArticle makes. a redd.it short link that Cloudflare reported no final URL for takes
// the post's permalink, so the article's relative links resolve on www.reddit.com; every other link, a share link
// to a comment included, keeps its own address
func (reddit) article(body, pageURL string) (page, finalURL string, ok bool) {
	page, permalink, ok := redditArticle(body)
	if !ok {
		return "", "", false
	}
	if permalink != "" && isRedditShortLink(pageURL) {
		return page, permalink, true
	}
	return page, pageURL, true
}

// redditDomain is Reddit's own domain; its subdomains are Reddit too
const redditDomain = "reddit.com"

// isRedditURL reports whether the URL is on reddit.com, one of its subdomains, or a redd.it or v.redd.it short
// link, which lead to a post page
func isRedditURL(pageURL string) bool {
	u, err := url.Parse(pageURL)
	if err != nil {
		return false
	}
	return isRedditHost(strings.ToLower(u.Hostname()))
}

// isRedditHost reports whether the lower-case host is reddit.com, one of its subdomains, or redd.it or v.redd.it
func isRedditHost(host string) bool {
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
// lead image, and its date. permalink is the post's own address, absolute, or empty when the page does not give it.
// ok is false when the page is not a post page: a listing, such as a community's front page, holds many posts and no
// comments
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
		_, _ = b.WriteString(cleanFragment(text))
	} else if text := post.Find(`div[slot="text-body"]`).First(); text.Length() > 0 {
		_, _ = b.WriteString(cleanFragment(text))
	}

	var comments []comment
	doc.Find("shreddit-comment").Each(func(_ int, c *goquery.Selection) {
		if c.ParentsFiltered("shreddit-comment").Length() == 0 {
			comments = append(comments, redditComment(c))
		}
	})
	if rendered := renderComments(comments); rendered != "" {
		_, _ = b.WriteString("<h2>Comments</h2>")
		_, _ = b.WriteString(rendered)
	}
	_, _ = b.WriteString("</article>")

	var head strings.Builder
	_, _ = head.WriteString(publishedTag(redditPosted(post)))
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
	return articlePage(title, head.String(), b.String()), permalink, true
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
	if posted := redditPosted(post); !posted.IsZero() {
		parts = append(parts, posted.Format("2 Jan 2006"))
	}
	if n, err := strconv.Atoi(post.AttrOr("score", "")); err == nil {
		parts = append(parts, plural(n, "point"))
	}
	if n, err := strconv.Atoi(post.AttrOr("comment-count", "")); err == nil {
		parts = append(parts, plural(n, "comment"))
	}
	return strings.Join(parts, " · ")
}

// redditPosted is when the post was made, in UTC, zero when the post does not say
func redditPosted(post *goquery.Selection) time.Time {
	ts, err := time.Parse("2006-01-02T15:04:05.999999-0700", post.AttrOr("created-timestamp", ""))
	if err != nil {
		return time.Time{}
	}
	return ts.UTC()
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

// redditComment is one comment with its author and score, and its replies nested under it. a comment by
// AutoModerator keeps only its replies, since its text is a community's boilerplate while the replies to it are people's
func redditComment(c *goquery.Selection) comment {
	var replies []comment
	c.Find("shreddit-comment").Each(func(_ int, r *goquery.Selection) {
		if r.ParentsFiltered("shreddit-comment").First().IsSelection(c) {
			replies = append(replies, redditComment(r))
		}
	})

	var text string
	automod := strings.EqualFold(c.AttrOr("author", ""), "AutoModerator")
	c.Find(`div[slot="comment"]`).EachWithBreak(func(_ int, s *goquery.Selection) bool {
		if automod {
			return false
		}
		if s.ParentsFiltered("shreddit-comment").First().IsSelection(c) {
			text = cleanFragment(s)
			return false
		}
		return true
	})

	head := "u/" + c.AttrOr("author", "[deleted]")
	if n, err := strconv.Atoi(c.AttrOr("score", "")); err == nil {
		head += " · " + plural(n, "point")
	}
	return comment{head: head, text: text, replies: replies}
}

// plural is the count with the noun, made plural with an "s" for any count but one
func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return strconv.Itoa(n) + " " + noun + "s"
}
