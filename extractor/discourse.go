package extractor

import (
	"fmt"
	"html"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"
	xhtml "golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// Discourse forums run on hosts of their own, so a page of one is known by its markup and not by its address. A
// client the forum does not take for a crawler gets a page drawn by a script, with the topic for readers without
// scripts inside noscript, which every parser skips; readeck given that text can drop all replies, or the author of
// the first post. discourse reads the posts themselves: the first one, then the replies in the order of the topic

// discourse is the code for topics of Discourse forums
type discourse struct{}

func (discourse) name() string { return "discourse" }

// discourseDoc is the page with what noscript holds as elements, nil for a page of anything but Discourse
func discourseDoc(body string) *goquery.Document {
	if !strings.Contains(body, "Discourse") {
		return nil
	}
	root, err := xhtml.ParseWithOptions(strings.NewReader(body), xhtml.ParseOptionEnableScripting(false))
	if err != nil {
		return nil
	}
	doc := goquery.NewDocumentFromNode(root)
	if doc.Find(`meta[name="generator"][content^="Discourse "]`).Length() == 0 {
		return nil
	}
	return doc
}

// discoursePosts are the posts of the topic as Discourse gives them to crawlers and to readers without scripts. it
// is empty for a list of topics, and for a page on which a script has already drawn the posts: the browser may have
// moved on to another topic since, while noscript still holds the first one. a post inside another is a part of it:
// Discourse makes none, and a page nesting them would give an article hundreds of times its size
func discoursePosts(doc *goquery.Document) *goquery.Selection {
	posts := doc.Find(".crawler-post").Has(".post").FilterFunction(func(_ int, post *goquery.Selection) bool {
		return post.ParentsFiltered(".crawler-post").Length() == 0
	})
	if doc.Find(".topic-post, article[data-post-id]").Length() > 0 {
		return posts.Slice(0, 0)
	}
	return posts
}

// reads reports whether the page is a topic article can read
func (discourse) reads(body string) bool {
	doc := discourseDoc(body)
	return doc != nil && discoursePosts(doc).Length() > 0
}

// article is the first post under a line with its author and date, then the replies. a page that does not start with
// the first post, such as a later page of a long topic, names the topic instead, and a link to a single reply gives
// that reply. a topic of several pages ends with a link to the next one
func (discourse) article(body, pageURL string) (page, finalURL string, ok bool) {
	doc := discourseDoc(body)
	if doc == nil {
		return "", "", false
	}
	posts := discoursePosts(doc)
	if posts.Length() == 0 {
		return "", "", false
	}

	topic := doc.Find("#topic-title h1 a").First()
	title := strings.TrimSpace(topic.Text())
	if title == "" {
		title = strings.TrimSpace(doc.Find("title").First().Text())
	}

	opening := strings.TrimPrefix(strings.TrimSpace(posts.First().Find(`.crawler-post-meta [itemprop="position"]`).Text()), "#") == "1"
	var b strings.Builder
	_, _ = b.WriteString("<article>")
	if href := topic.AttrOr("href", ""); !opening && href != "" {
		fmt.Fprintf(&b, `<p>On: <a href="%s">%s</a></p>`, html.EscapeString(href), html.EscapeString(title))
	}
	replies := posts
	if opening || posts.Length() == 1 {
		if byline := discourseByline(posts.First()); byline != "" {
			fmt.Fprintf(&b, "<p>%s</p>", html.EscapeString(byline))
		}
		_, _ = b.WriteString(discourseText(posts.First()))
		replies = posts.Slice(1, posts.Length())
	}

	var comments []comment
	replies.Each(func(_ int, post *goquery.Selection) {
		comments = append(comments, comment{head: discourseByline(post), text: discourseText(post)})
	})
	if rendered := renderComments(comments); rendered != "" {
		_, _ = b.WriteString("<h2>Replies</h2>")
		_, _ = b.WriteString(rendered)
	}
	if next := doc.Find(`.crawler-post a[rel="next"]`).First().AttrOr("href", ""); next != "" {
		fmt.Fprintf(&b, `<p><a href="%s">More replies on the forum</a></p>`, html.EscapeString(next))
	}
	_, _ = b.WriteString("</article>")

	var head strings.Builder
	// the page's own publication tag holds the last edit of a wiki post
	_, _ = head.WriteString(publishedTag(discoursePosted(posts.First())))
	doc.Find(`meta[property="og:image"], meta[name="twitter:image"]`).Each(func(_ int, m *goquery.Selection) {
		if h, err := goquery.OuterHtml(m); err == nil {
			_, _ = head.WriteString(h)
		}
	})
	return articlePage(title, head.String(), b.String()), pageURL, true
}

// discourseByline is the author and the date of a post, as far as it shows them; replies that cannot answer a question
// carry no microdata
func discourseByline(post *goquery.Selection) string {
	var parts []string
	if author := strings.TrimSpace(post.Find(".crawler-post-meta .creator a").First().Text()); author != "" {
		parts = append(parts, author)
	}
	if posted := discoursePosted(post); !posted.IsZero() {
		parts = append(parts, posted.Format("2 Jan 2006"))
	}
	return strings.Join(parts, " · ")
}

// discoursePosted is when a post was made, in UTC, zero when it does not say. in an edited post of Discourse before
// 2.8 the only time element is the edit
func discoursePosted(post *goquery.Selection) time.Time {
	date := post.Find(`.crawler-post-meta [itemprop="datePublished"]`).First()
	if date.Length() == 0 {
		date = post.Find(".crawler-post-meta time").First()
	}
	posted, err := time.Parse(time.RFC3339, date.AttrOr("datetime", date.AttrOr("content", "")))
	if err != nil {
		return time.Time{}
	}
	return posted.UTC()
}

// discourseText is the html of a post's text without what the forum adds around pictures, quotes and headings. an
// emoji, which is a picture sized by the forum's styles, becomes its name, as ":tada:", and a heading of the first
// level the second, since the title of the topic is above it. the count of a poll's voters goes, as it is 0 until a
// script fills it in, an uploaded video, which a script would draw, becomes its poster and a link, and a box of a
// checklist, drawn by its class, becomes "[x]" or "[ ]"
func discourseText(post *goquery.Selection) string {
	text := post.Find(".post").First()
	text.Find(".quote-controls, img.avatar, img.site-icon, .lightbox .meta, .poll-info").Remove()
	text.Find("a.anchor").Each(func(_ int, a *goquery.Selection) {
		if strings.TrimSpace(a.Text()) == "" {
			a.Remove()
		}
	})
	text.Find("img.emoji").Each(func(_ int, img *goquery.Selection) {
		img.ReplaceWithHtml(html.EscapeString(img.AttrOr("alt", "")))
	})
	text.Find("[data-video-src]").Each(func(_ int, video *goquery.Selection) {
		var poster string
		if src := video.AttrOr("data-thumbnail-src", ""); src != "" {
			poster = `<figure><img src="` + html.EscapeString(src) + `" alt=""/></figure>`
		}
		video.ReplaceWithHtml(poster + `<p><a href="` + html.EscapeString(video.AttrOr("data-video-src", "")) + `">Video</a></p>`)
	})
	text.Find(".chcklst-box").Each(func(_ int, box *goquery.Selection) {
		if box.HasClass("checked") {
			box.SetText("[x]")
			return
		}
		box.SetText("[ ]")
	})
	text.Find("h1").Each(func(_ int, h *goquery.Selection) { n := h.Get(0); n.Data, n.DataAtom = "h2", atom.H2 })
	return cleanFragment(text)
}
