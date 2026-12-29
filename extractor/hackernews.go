package extractor

import (
	"fmt"
	"html"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"
)

// Hacker News lays out a discussion as one table per comment, its depth given by the width of a spacer picture,
// which readeck keeps as hundreds of nested tables and spacers. hackerNews reads the item page itself instead: the
// story or comment at the top, then the comments in the order the page ranks them, each reply nested under its
// comment. the page, unlike the Algolia API, gives that order

// hackerNews is the site of Hacker News item pages, news.ycombinator.com/item?id=N
type hackerNews struct{}

const hackerNewsHost = "news.ycombinator.com"

func (hackerNews) name() string          { return "hackernews" }
func (hackerNews) owns(host string) bool { return host == hackerNewsHost }

func (hackerNews) match(pageURL string) bool {
	u, err := url.Parse(pageURL)
	if err != nil || !strings.EqualFold(u.Hostname(), hackerNewsHost) || u.Path != "/item" {
		return false
	}
	_, err = strconv.Atoi(u.Query().Get("id"))
	return err == nil
}

func (hackerNews) fetchURL(pageURL string) string { return pageURL }
func (hackerNews) browser() bool                  { return false }

// article is the item at the top of the page, a line with its points, author, date and comment count, the link it
// shares and its text, then the comments. ok is false for a page with no item, such as an unknown id
func (hackerNews) article(body, pageURL string) (page, finalURL string, ok bool) {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(body))
	if err != nil {
		return "", "", false
	}
	item := doc.Find("table.fatitem").First()
	if item.Length() == 0 {
		return "", "", false
	}

	title := strings.TrimSpace(item.Find(".titleline > a").First().Text())
	if title == "" {
		title = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(doc.Find("title").First().Text()), "| Hacker News"))
	}

	var b strings.Builder
	_, _ = b.WriteString("<article>")
	if meta := hackerNewsMeta(item); meta != "" {
		fmt.Fprintf(&b, "<p>%s</p>", html.EscapeString(meta))
	}
	if href := item.Find(".titleline > a").First().AttrOr("href", ""); href != "" && !strings.HasPrefix(href, "item?") {
		fmt.Fprintf(&b, `<p><a href="%[1]s">%[1]s</a></p>`, html.EscapeString(href))
	}
	if story := item.Find(".onstory > a").First(); story.Length() > 0 {
		// a comment's own page: the story it is on
		name := strings.TrimSpace(story.AttrOr("title", story.Text()))
		fmt.Fprintf(&b, `<p>On: <a href="%s">%s</a></p>`, html.EscapeString(story.AttrOr("href", "")), html.EscapeString(name))
	}
	if text := item.Find(".toptext, .commtext").First(); text.Length() > 0 {
		_, _ = b.WriteString(hackerNewsParagraphs(cleanFragment(text)))
	}
	_, _ = b.WriteString(hackerNewsPoll(item))
	if comments := renderComments(hackerNewsComments(doc)); comments != "" {
		_, _ = b.WriteString("<h2>Comments</h2>")
		_, _ = b.WriteString(comments)
	}
	if more := doc.Find("a.morelink").First().AttrOr("href", ""); more != "" {
		fmt.Fprintf(&b, `<p><a href="%s">More comments on Hacker News</a></p>`, html.EscapeString(more))
	}
	_, _ = b.WriteString("</article>")
	return articlePage(title, publishedTag(hackerNewsPosted(item)), b.String()), pageURL, true
}

// hackerNewsMeta is the line above the item, such as "184 points · crhulls · 14 Mar 2024 · 341 comments", leaving out
// what the item does not show
func hackerNewsMeta(item *goquery.Selection) string {
	var parts []string
	if score := strings.TrimSpace(item.Find(".score").First().Text()); score != "" {
		parts = append(parts, score)
	}
	parts = append(parts, hackerNewsByline(item)...)
	item.Find(".subline > a, .subtext > a").EachWithBreak(func(_ int, a *goquery.Selection) bool {
		t := strings.Join(strings.Fields(strings.ReplaceAll(a.Text(), " ", " ")), " ")
		if strings.HasSuffix(t, " comments") || strings.HasSuffix(t, " comment") {
			parts = append(parts, t)
			return false
		}
		return true
	})
	return strings.Join(parts, " · ")
}

// hackerNewsUser selects the link to the author's profile, which has the hnuser class only on some pages
const hackerNewsUser = `a.hnuser, a[href^="user?id="]`

// hackerNewsByline is the author and the date of an item or a comment, as far as it shows them
func hackerNewsByline(s *goquery.Selection) []string {
	var parts []string
	if user := strings.TrimSpace(s.Find(hackerNewsUser).First().Text()); user != "" {
		parts = append(parts, user)
	}
	if posted := hackerNewsPosted(s); !posted.IsZero() {
		parts = append(parts, posted.Format("2 Jan 2006"))
	}
	return parts
}

// hackerNewsPosted is when an item or a comment was posted, in UTC, zero when the page does not say: the title of
// its age holds the time, followed by the Unix time on newer pages
func hackerNewsPosted(s *goquery.Selection) time.Time {
	f := strings.Fields(s.Find(".age").First().AttrOr("title", ""))
	if len(f) == 0 {
		return time.Time{}
	}
	ts, err := time.Parse("2006-01-02T15:04:05", f[0])
	if err != nil {
		return time.Time{}
	}
	return ts
}

// hackerNewsPoll is the list of a poll's options, each with its points, empty for an item that is no poll. the
// options are rows of the item's table with a comment cell, followed by a row with the option's score
func hackerNewsPoll(item *goquery.Selection) string {
	if item.Find(".titleline").Length() == 0 {
		return hackerNewsPollOption(item)
	}
	var b strings.Builder
	item.Find("td.comment").Each(func(_ int, cell *goquery.Selection) {
		text := html.EscapeString(strings.Join(strings.Fields(cell.Text()), " "))
		if text == "" {
			return
		}
		score := strings.TrimSpace(cell.ParentsFiltered("tr").First().Next().Find(".score").First().Text())
		if score != "" {
			text += " (" + html.EscapeString(score) + ")"
		}
		_, _ = b.WriteString("<li>" + text + "</li>")
	})
	if b.Len() == 0 {
		return ""
	}
	return "<ul>" + b.String() + "</ul>"
}

// hackerNewsPollOption is an option's own page: the option's text, its points being in the line above it, and a
// link to the poll it belongs to. empty for an item that is no poll option
func hackerNewsPollOption(item *goquery.Selection) string {
	text := html.EscapeString(strings.Join(strings.Fields(item.Find("td.comment").First().Text()), " "))
	if text == "" {
		return ""
	}
	page := "<p>" + text + "</p>"
	item.Find(".comhead a").EachWithBreak(func(_ int, a *goquery.Selection) bool {
		if strings.TrimSpace(a.Text()) != "parent" {
			return true
		}
		page += `<p>An option of <a href="` + html.EscapeString(a.AttrOr("href", "")) + `">this poll</a></p>`
		return false
	})
	return page
}

// hackerNewsHidden are the marks HN puts on a comment it hides: its head says so, and its text, when the page still
// gives it, is collapsed
var hackerNewsHidden = []string{"[flagged]", "[dead]", "[deleted]"}

// hackerNewsComments are the comments of the page in the order it shows them, each reply under its comment. the
// page gives each comment's depth in the indent attribute of its first cell. a deleted, flagged or dead comment
// keeps only its replies, whether the page leaves out its text or still gives it collapsed
func hackerNewsComments(doc *goquery.Document) []comment {
	var flat []depthComment
	doc.Find("table.comment-tree tr.athing.comtr").Each(func(_ int, row *goquery.Selection) {
		depth, err := strconv.Atoi(row.Find("td.ind").First().AttrOr("indent", "0"))
		if err != nil || depth < 0 {
			depth = 0
		}
		c := comment{head: strings.Join(hackerNewsByline(row), " · ")}
		head := row.Find(".comhead").First().Text()
		hidden := slices.ContainsFunc(hackerNewsHidden, func(mark string) bool { return strings.Contains(head, mark) })
		if row.Find(hackerNewsUser).Length() > 0 && !hidden {
			if text := row.Find(".commtext").First(); text.Length() > 0 {
				text = text.Clone()
				text.Find(".reply").Remove()
				c.text = hackerNewsParagraphs(cleanFragment(text))
			}
		}
		flat = append(flat, depthComment{depth: depth, c: c})
	})
	nested, _ := nestComments(flat, 0, -1)
	return nested
}

// depthComment is a comment of a flat list with its depth, 0 for a comment on the item
type depthComment struct {
	depth int
	c     comment
}

// nestComments is the comments of flat from index i on that are deeper than parent and come before the next one
// that is not, each with the deeper ones after it as its replies, and the index after them
func nestComments(flat []depthComment, i, parent int) (nested []comment, next int) {
	for i < len(flat) && flat[i].depth > parent {
		c, depth := flat[i].c, flat[i].depth
		c.replies, i = nestComments(flat, i+1, depth)
		nested = append(nested, c)
	}
	return nested, i
}

// hackerNewsParagraphs puts the text before the first paragraph of a Hacker News text, which the site leaves bare,
// in a paragraph of its own
func hackerNewsParagraphs(text string) string {
	first := len(text)
	for _, tag := range []string{"<p>", "<pre>"} {
		if i := strings.Index(text, tag); i >= 0 && i < first {
			first = i
		}
	}
	if strings.TrimSpace(text[:first]) == "" {
		return text
	}
	return "<p>" + strings.TrimSpace(text[:first]) + "</p>" + text[first:]
}
