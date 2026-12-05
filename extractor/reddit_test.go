package extractor

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ukeeper/ukeeper-readability/datastore"
	"github.com/ukeeper/ukeeper-readability/extractor/mocks"
)

func TestIsRedditURL(t *testing.T) {
	tests := []struct {
		url  string
		want bool
	}{
		{"https://www.reddit.com/r/golang/comments/abc/title/", true},
		{"https://old.reddit.com/r/golang/comments/abc/title/", true},
		{"https://reddit.com/r/golang/s/AbCdEf", true},
		{"https://redd.it/abc123", true},
		{"https://v.redd.it/abc123", true},
		{"https://i.redd.it/picture.jpeg", false},
		{"https://WWW.Reddit.COM/r/golang/", true},
		{"https://notreddit.com/r/golang/", false},
		{"https://reddit.com.example.org/", false},
		{"https://example.com/?u=https://www.reddit.com/", false},
		{"::not a url", false},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, isRedditURL(tt.url), tt.url)
	}
}

func TestIsRedditShortLink(t *testing.T) {
	tests := []struct {
		url  string
		want bool
	}{
		{"https://redd.it/abc123", true},
		{"https://v.redd.it/abc123", true},
		{"https://www.reddit.com/r/golang/s/AbCdEf", false},
		{"https://www.reddit.com/r/golang/comments/abc/title/", false},
		{"https://www.reddit.com/r/golang/comments/abc/comment/def/", false},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, isRedditShortLink(tt.url), tt.url)
	}
}

func TestRedditPageURL(t *testing.T) {
	tests := []struct{ in, want string }{
		{"https://old.reddit.com/r/golang/comments/abc/title/?sort=top", "https://www.reddit.com/r/golang/comments/abc/title/?sort=top"},
		{"https://reddit.com/r/golang/s/AbCdEf", "https://www.reddit.com/r/golang/s/AbCdEf"},
		{"https://m.reddit.com/r/golang/", "https://www.reddit.com/r/golang/"},
		{"https://www.reddit.com/r/golang/", "https://www.reddit.com/r/golang/"},
		{"https://redd.it/abc123", "https://redd.it/abc123"},
		{"https://example.com/page", "https://example.com/page"},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, redditPageURL(tt.in), tt.in)
	}
}

func TestRedditArticle(t *testing.T) {
	body, err := os.ReadFile("testdata/sites/reddit/post.html")
	require.NoError(t, err)

	page, permalink, ok := redditArticle(string(body))
	require.True(t, ok)
	assert.Equal(t, "https://www.reddit.com/r/testsub/comments/abc123/testing_the_converter/", permalink)
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(page))
	require.NoError(t, err)

	assert.Equal(t, "Testing the converter with a long title", doc.Find("title").Text())
	article := doc.Find("article")
	require.Equal(t, 1, article.Length())
	text := strings.Join(strings.Fields(article.Text()), " ")

	assert.Contains(t, text, "r/testsub · u/poster_one · 31 May 2026 · 108 points · 5 comments")
	assert.Equal(t, "https://i.example.com/picture.jpeg", article.Find("figure img").AttrOr("src", ""), "the post's picture")
	assert.Contains(t, text, "Summary: the first paragraph of the post.")
	assert.Equal(t, "https://example.com/source", article.Find(`a:contains("a link")`).AttrOr("href", ""), "a link inside a web component is kept")
	assert.NotContains(t, page, "trackPost", "scripts are dropped")
	assert.NotContains(t, page, "cookies", "nothing outside the post and comments")
	assert.NotContains(t, page, "class=", "layout attributes are dropped")
	assert.Equal(t, "4", article.Find("ol").AttrOr("start", ""), "a list keeps its numbering")
	assert.NotContains(t, page, "faceplate-", "web components are replaced by what they hold")
	assert.NotContains(t, text, "I am a bot", "AutoModerator's text is left out")
	erin := article.Find(`div:contains("Reply from erin to the bot.")`).Last()
	assert.Contains(t, erin.Find("p b").First().Text(), "u/erin · 4 points", "replies to AutoModerator are kept")
	assert.Equal(t, "https://i.example.com/og.jpeg", doc.Find(`meta[property="og:image"]`).AttrOr("content", ""), "the lead image fallback is kept")

	assert.Equal(t, "Comments", article.Find("h2").Text())
	// replies nest under their comment: carol's reply sits inside bob's, which sits inside alice's
	alice := article.Find(`div:contains("Top comment from alice.")`).Last()
	assert.Contains(t, alice.Find("p b").First().Text(), "u/alice · 12 points")
	bob := alice.Find("blockquote > div").First()
	assert.Contains(t, bob.Text(), "u/bob · 3 points")
	assert.Contains(t, bob.Find("blockquote").Text(), "Reply from carol to bob.")
	assert.Equal(t, 1, strings.Count(text, "Reply from carol to bob."), "a reply appears once")

	// a deleted comment keeps its replies without a heading of its own
	assert.Contains(t, text, "Reply to a deleted comment.")
	assert.Contains(t, text, "u/dave · -2 points")
	assert.NotContains(t, text, "u/[deleted]")
}

func TestRedditArticleWithoutPost(t *testing.T) {
	_, _, ok := redditArticle("<html><body><p>Reddit is down</p></body></html>")
	assert.False(t, ok)

	// a listing holds several posts and is not one post's page
	_, _, ok = redditArticle(`<html><body><shreddit-post view-context="SubredditFeed" post-title="one"></shreddit-post>` +
		`<shreddit-post view-context="SubredditFeed" post-title="two"></shreddit-post></body></html>`)
	assert.False(t, ok)
}

func TestRedditArticlePicksThePagePost(t *testing.T) {
	// the post page's own post is an image post without text; a related post on the page has text
	page, _, ok := redditArticle(`<html><body>` +
		`<shreddit-post view-context="AggregateFeed" post-title="related"><div slot="text-body"><p>related text</p></div></shreddit-post>` +
		`<shreddit-post view-context="CommentsPage" post-title="main" post-type="image" content-href="https://i.example.com/main.jpeg"></shreddit-post>` +
		`</body></html>`)
	require.True(t, ok)
	assert.Contains(t, page, "<title>main</title>")
	assert.Contains(t, page, "https://i.example.com/main.jpeg")
	assert.NotContains(t, page, "related text", "another post's text is not the page post's")
}

func TestRedditPostMedia(t *testing.T) {
	media := func(post string) string {
		doc, err := goquery.NewDocumentFromReader(strings.NewReader(post))
		require.NoError(t, err)
		return redditPostMedia(doc.Find("shreddit-post"))
	}
	assert.Equal(t, `<p><a href="https://example.com/a?b=1&amp;c=2">https://example.com/a?b=1&amp;c=2</a></p>`,
		media(`<shreddit-post post-type="link" content-href="https://example.com/a?b=1&amp;c=2"></shreddit-post>`))
	assert.Equal(t, `<figure><img src="https://i.example.com/1.jpg" alt=""/></figure><figure><img src="https://i.example.com/2.jpg" alt=""/></figure>`,
		media(`<shreddit-post post-type="gallery"><gallery-carousel><ul><li><img src="https://i.example.com/1.jpg"></li>`+
			`<li><img data-lazy-src="https://i.example.com/2.jpg"></li></ul></gallery-carousel></shreddit-post>`))
	assert.Equal(t, `<figure><img src="https://i.example.com/poster.png" alt=""/></figure><p><a href="/r/x/comments/1/v/">Video on Reddit</a></p>`,
		media(`<shreddit-post post-type="video" permalink="/r/x/comments/1/v/"><shreddit-player poster="https://i.example.com/poster.png"></shreddit-player></shreddit-post>`))
	assert.Empty(t, media(`<shreddit-post post-type="text"></shreddit-post>`))
}

func TestRedditRoutedThroughCloudflare(t *testing.T) {
	fixture, err := os.ReadFile("testdata/sites/reddit/post.html")
	require.NoError(t, err)
	page := func(body string) func(context.Context, string) (*RetrieveResult, error) {
		return func(_ context.Context, reqURL string) (*RetrieveResult, error) {
			h := make(http.Header)
			h.Set("Content-Type", "text/html; charset=utf-8")
			return &RetrieveResult{Body: []byte(body), URL: reqURL, Header: h}, nil
		}
	}
	const oldURL = "https://old.reddit.com/r/testsub/comments/abc123/testing_the_converter/"

	tests := []struct {
		name         string
		cfConfigured bool
		rule         datastore.Rule
		wantHTTPURL  string
		wantCFURL    string
		wantComments bool
	}{
		{name: "Cloudflare whatever the rule says", cfConfigured: true, rule: datastore.Rule{Domain: "old.reddit.com", UseCloudflare: false},
			wantCFURL: "https://www.reddit.com/r/testsub/comments/abc123/testing_the_converter/", wantComments: true},
		{name: "direct fetch without Cloudflare", wantHTTPURL: oldURL, wantComments: true},
		{name: "a rule with a selector reads the page itself", cfConfigured: true, rule: datastore.Rule{Domain: "old.reddit.com", Content: "shreddit-post"},
			wantCFURL: oldURL},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			httpR := &RetrieverMock{RetrieveFunc: page(string(fixture))}
			cfR := &RetrieverMock{RetrieveFunc: page(string(fixture))}
			lr := UReadability{TimeOut: time.Second, SnippetSize: 200, Retriever: httpR, CFFallback: true,
				Rules: &mocks.RulesMock{GetFunc: func(context.Context, string) (datastore.Rule, bool) { return tt.rule, tt.rule.Domain != "" }}}
			if tt.cfConfigured {
				lr.CFRetriever = cfR
			}

			res, err := lr.Extract(context.Background(), oldURL)
			require.NoError(t, err)
			if tt.wantCFURL != "" {
				require.Len(t, cfR.RetrieveCalls(), 1)
				assert.Equal(t, tt.wantCFURL, cfR.RetrieveCalls()[0].URL)
				assert.Empty(t, httpR.RetrieveCalls())
			}
			if tt.wantHTTPURL != "" {
				require.Len(t, httpR.RetrieveCalls(), 1)
				assert.Equal(t, tt.wantHTTPURL, httpR.RetrieveCalls()[0].URL)
			}
			if !tt.wantComments {
				assert.NotContains(t, res.Rich, "<h2>Comments</h2>", "the rule's selector, not the converter")
				return
			}
			assert.Equal(t, "Testing the converter with a long title", res.Title)
			assert.Contains(t, res.Rich, "<h2>Comments</h2>")
			assert.Contains(t, res.Content, "Reply from carol to bob.")
			assert.NotContains(t, res.Content, "cookies")
		})
	}
}

func TestRedditArticleKeepsTitleWords(t *testing.T) {
	// the article does not repeat the title, so the title's words stay in the text
	body := `<html><body><shreddit-post view-context="CommentsPage" post-title="Summary" permalink="/r/x/comments/1/summary/">` +
		`<div slot="text-body"><div property="schema:articleBody"><p>Summary: the first paragraph.</p></div></div></shreddit-post></body></html>`
	page := func(_ context.Context, reqURL string) (*RetrieveResult, error) {
		h := make(http.Header)
		h.Set("Content-Type", "text/html; charset=utf-8")
		return &RetrieveResult{Body: []byte(body), URL: reqURL, Header: h}, nil
	}
	lr := UReadability{TimeOut: time.Second, SnippetSize: 200, Retriever: &RetrieverMock{RetrieveFunc: page}, CFRetriever: &RetrieverMock{RetrieveFunc: page}}
	res, err := lr.Extract(context.Background(), "https://redd.it/1")
	require.NoError(t, err)
	assert.Contains(t, res.Content, "Summary: the first paragraph.")
	assert.Equal(t, "https://www.reddit.com/r/x/comments/1/summary/", res.URL, "a short link takes the post's own address")
	assert.Equal(t, "www.reddit.com", res.Domain)

	const commentLink = "https://www.reddit.com/r/x/comments/1/summary/comment/def/?context=3"
	res, err = lr.Extract(context.Background(), commentLink)
	require.NoError(t, err)
	assert.Equal(t, commentLink, res.URL, "a link to a comment keeps its own address")

	const shareLink = "https://www.reddit.com/r/x/s/AbCdEf"
	res, err = lr.Extract(context.Background(), shareLink)
	require.NoError(t, err)
	assert.Equal(t, shareLink, res.URL, "a share link, which may lead to a comment, keeps its own address")
}

func TestRedditOldHostRuleKeepsItsHost(t *testing.T) {
	var got string
	cf := &RetrieverMock{RetrieveFunc: func(_ context.Context, reqURL string) (*RetrieveResult, error) {
		got = reqURL
		h := make(http.Header)
		h.Set("Content-Type", "text/html; charset=utf-8")
		return &RetrieveResult{Body: []byte(`<html><body><div class="usertext-body"><p>old layout text</p></div></body></html>`), URL: reqURL, Header: h}, nil
	}}
	lr := UReadability{TimeOut: time.Second, SnippetSize: 200, Retriever: &RetrieverMock{}, CFRetriever: cf,
		Rules: &mocks.RulesMock{GetFunc: func(context.Context, string) (datastore.Rule, bool) {
			return datastore.Rule{Domain: "old.reddit.com", Content: ".usertext-body", Enabled: true}, true
		}}}
	res, err := lr.Extract(context.Background(), "https://old.reddit.com/r/x/comments/1/t/")
	require.NoError(t, err)
	assert.Equal(t, "https://old.reddit.com/r/x/comments/1/t/", got, "a rule with a selector reads its own host")
	assert.Contains(t, res.Content, "old layout text")
}
