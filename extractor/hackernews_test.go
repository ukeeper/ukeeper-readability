package extractor

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ukeeper/ukeeper-readability/datastore"
	"github.com/ukeeper/ukeeper-readability/extractor/mocks"
)

func TestHackerNewsMatch(t *testing.T) {
	tests := []struct {
		url  string
		want bool
	}{
		{"https://news.ycombinator.com/item?id=39699100", true},
		{"https://NEWS.ycombinator.com/item?id=1&p=2", true},
		{"http://news.ycombinator.com/item?id=1", true},
		{"https://news.ycombinator.com/news", false},
		{"https://news.ycombinator.com/item", false},
		{"https://news.ycombinator.com/item?id=abc", false},
		{"https://news.ycombinator.com/user?id=pg", false},
		{"https://www.ycombinator.com/item?id=1", false},
		{"https://example.com/item?id=1", false},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, hackerNews{}.match(tt.url), tt.url)
	}
}

func TestHackerNewsArticle(t *testing.T) {
	body, err := os.ReadFile("testdata/sites/hackernews/item.html")
	require.NoError(t, err)
	const itemURL = "https://news.ycombinator.com/item?id=100"
	page, finalURL, ok := hackerNews{}.article(string(body), itemURL)
	require.True(t, ok)
	assert.Equal(t, itemURL, finalURL)

	assert.Contains(t, page, "<title>Testing the converter with a story</title>")
	assert.Contains(t, page, "<p>42 points · zoe · 1 Nov 2026 · 6 comments</p>")
	assert.Contains(t, page, `<p><a href="https://example.com/story">https://example.com/story</a></p>`)
	assert.Contains(t, page, `<div><p><b>alice · 1 Nov 2026</b></p><p>First top comment, ranked first.</p>`+
		`<p>Second paragraph with <a href="item?id=7">a link</a>.</p>`, "the bare first paragraph gets a paragraph of its own")
	assert.Contains(t, page, `<blockquote><div><p><b>bob · 2 Nov 2026</b></p><p>Reply from bob to alice.</p>`+
		`<blockquote><div><p><b>carol · 3 Nov 2026</b></p><p>Reply from carol to bob.</p></div></blockquote></div></blockquote>`,
		"replies nest under their comment")
	assert.Contains(t, page, `<div><blockquote><div><p><b>dave · 2 Nov 2026</b></p><p>Reply from dave to a flagged comment.</p></div>`+
		`<div><blockquote><div><p><b>peggy · 3 Nov 2026</b></p><p>Reply from peggy to a collapsed comment.</p></div></blockquote></div>`+
		`</blockquote></div>`, "a flagged comment keeps only its replies, whether the page gives its text or not")
	for _, hidden := range []string{"mallory", "Flagged text", "trent"} {
		assert.NotContains(t, page, hidden, "flagged comments leave out their author and text")
	}
	assert.Contains(t, page, "<pre><code>  x := 1\n</code></pre>")
	assert.Less(t, strings.Index(page, "alice"), strings.Index(page, "erin"), "comments keep the page's order")
	assert.Contains(t, page, `<p><a href="item?id=100&amp;p=2">More comments on Hacker News</a></p>`)
	for _, gone := range []string{"[flagged]", "reply?id", "<img", "<table", "upvote", "class=", "hide?id"} {
		assert.NotContains(t, page, gone)
	}
}

func TestHackerNewsArticleTextItems(t *testing.T) {
	t.Run("Ask HN text", func(t *testing.T) {
		page, _, ok := hackerNews{}.article(`<html><head><title>Ask HN: Why? | Hacker News</title></head><body>`+
			`<table class="fatitem"><tr class="athing submission"><td><span class="titleline"><a href="item?id=5">Ask HN: Why?</a></span></td></tr>`+
			`<tr><td class="subtext"><span class="subline"><span class="score">3 points</span> by <a href="user?id=amy">amy</a> `+
			`<a href="item?id=5">discuss</a></span></td></tr><tr><td><div class="toptext">Bare start.<p>Second.</div></td></tr></table></body></html>`,
			"https://news.ycombinator.com/item?id=5")
		require.True(t, ok)
		assert.Contains(t, page, "<title>Ask HN: Why?</title>")
		assert.Contains(t, page, "<p>3 points · amy</p><p>Bare start.</p><p>Second.</p>", "no link to the item itself")
		assert.NotContains(t, page, "Comments")
	})
	t.Run("a comment's own page", func(t *testing.T) {
		page, _, ok := hackerNews{}.article(`<html><head><title>A comment text | Hacker News</title></head><body>`+
			`<table class="fatitem"><tr class="athing"><td class="default"><span class="comhead"><a href="user?id=amy">amy</a> `+
			`<span class="onstory"> | on: <a href="item?id=1">A story</a></span></span><div class="comment"><div class="commtext">A comment text`+
			`</div></div></td></tr></table></body></html>`, "https://news.ycombinator.com/item?id=6")
		require.True(t, ok)
		assert.Contains(t, page, "<title>A comment text</title>")
		assert.Contains(t, page, `<p>amy</p><p>On: <a href="item?id=1">A story</a></p><p>A comment text</p>`, "the story it is on")
	})
	t.Run("a poll", func(t *testing.T) {
		option := func(id, text, score string) string {
			return `<tr class="athing" id="` + id + `"><td></td><td class="votelinks"></td><td class="comment"><div><font color="#000000">` + text +
				`</font></div></td></tr><tr><td colspan="2"></td><td class="default"><span class="comhead"><span class="score">` + score +
				`</span></span></td></tr><tr style="height:7px"/>`
		}
		page, _, ok := hackerNews{}.article(`<html><body><table class="fatitem"><tr class="athing submission"><td class="title">`+
			`<span class="titleline"><a href="item?id=9">Poll: Tabs or spaces?</a></span></td></tr><tr><td colspan="2"></td><td class="subtext">`+
			`<span class="subline"><span class="score">5 points</span> by <a href="user?id=amy">amy</a></span></td></tr>`+
			`<tr><td colspan="2"></td><td><div class="toptext"></div></td></tr><tr><td colspan="2"></td><td><table border="0">`+
			option("10", "Tabs &amp; more", "7 points")+option("11", "Spaces", "3 points")+`</table></td></tr></table></body></html>`,
			"https://news.ycombinator.com/item?id=9")
		require.True(t, ok)
		assert.Contains(t, page, "<p>5 points · amy</p><ul><li>Tabs &amp; more (7 points)</li><li>Spaces (3 points)</li></ul>")
	})
	t.Run("a poll option's own page", func(t *testing.T) {
		page, _, ok := hackerNews{}.article(`<html><head><title>Spaces | Hacker News</title></head><body><table class="fatitem">`+
			`<tr class="athing" id="11"><td></td><td class="votelinks"></td><td class="comment"><div><font color="#000000">Spaces</font></div>`+
			`</td></tr><tr><td colspan="2"></td><td class="default"><span class="comhead"><span class="score">3 points</span> | `+
			`<a href="item?id=9">parent</a></span></td></tr></table></body></html>`, "https://news.ycombinator.com/item?id=11")
		require.True(t, ok)
		assert.Contains(t, page, `<p>3 points</p><p>Spaces</p><p>An option of <a href="item?id=9">this poll</a></p>`)
		assert.Equal(t, 1, strings.Count(page, "3 points"), "the points once")
	})
	t.Run("not an item", func(t *testing.T) {
		_, _, ok := hackerNews{}.article(`<html><body><table class="itemlist"><tr class="athing submission"></tr></table></body></html>`,
			"https://news.ycombinator.com/item?id=7")
		assert.False(t, ok)
	})
}

func TestHackerNewsExtract(t *testing.T) {
	fixture, err := os.ReadFile("testdata/sites/hackernews/item.html")
	require.NoError(t, err)
	const itemURL = "https://news.ycombinator.com/item?id=100"
	newReader := func(rule datastore.Rule) (UReadability, *RetrieverMock) {
		r := &RetrieverMock{RetrieveFunc: func(_ context.Context, reqURL string) (*RetrieveResult, error) {
			h := make(http.Header)
			h.Set("Content-Type", "text/html; charset=utf-8")
			return &RetrieveResult{Body: fixture, URL: reqURL, Header: h}, nil
		}}
		return UReadability{TimeOut: time.Second, SnippetSize: 200, Retriever: r,
			Rules: &mocks.RulesMock{GetFunc: func(context.Context, string) (datastore.Rule, bool) { return rule, rule.Domain != "" }}}, r
	}

	lr, r := newReader(datastore.Rule{})
	res, err := lr.Extract(context.Background(), itemURL)
	require.NoError(t, err)
	require.Len(t, r.RetrieveCalls(), 1)
	assert.Equal(t, itemURL, r.RetrieveCalls()[0].URL)
	assert.Equal(t, "Testing the converter with a story", res.Title)
	assert.Equal(t, itemURL, res.URL)
	assert.Equal(t, "news.ycombinator.com", res.Domain)
	assert.NotContains(t, res.Rich, "<table", "comments are not layout tables")
	assert.NotContains(t, res.Rich, "<img", "no spacer pictures")
	assert.Contains(t, res.Rich, `<a href="https://news.ycombinator.com/item?id=7">a link</a>`)
	assert.Contains(t, res.Content, "Reply from carol to bob.")

	lr, _ = newReader(datastore.Rule{Domain: "news.ycombinator.com", Content: ".commtext", Enabled: true})
	res, err = lr.Extract(context.Background(), itemURL)
	require.NoError(t, err)
	assert.NotContains(t, res.Rich, "<h2>Comments</h2>", "a rule with a selector reads the page itself")
	assert.Contains(t, res.Content, "Reply from carol to bob.")
}

func TestNestComments(t *testing.T) {
	c := func(depth int, head string) depthComment {
		return depthComment{depth: depth, c: comment{head: head, text: head}}
	}
	got, next := nestComments([]depthComment{c(0, "a"), c(2, "b"), c(1, "c"), c(0, "d"), c(1, "e")}, 0, -1)
	assert.Equal(t, 5, next)
	assert.Equal(t, []comment{
		{head: "a", text: "a", replies: []comment{{head: "b", text: "b"}, {head: "c", text: "c"}}},
		{head: "d", text: "d", replies: []comment{{head: "e", text: "e"}}},
	}, got, "a comment deeper by more than one level is a reply to the last shallower one")
}
