package extractor

import (
	"context"
	"flag"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ukeeper/ukeeper-readability/datastore"
	"github.com/ukeeper/ukeeper-readability/extractor/mocks"
)

func TestPlan(t *testing.T) {
	def, cf, archive := &RetrieverMock{}, &RetrieverMock{}, &RetrieverMock{}
	const (
		page   = "https://example.com/a"
		oldRd  = "https://old.reddit.com/r/x/comments/1/t/"
		wwwRd  = "https://www.reddit.com/r/x/comments/1/t/"
		hnItem = "https://news.ycombinator.com/item?id=1"
	)
	tests := []struct {
		name                     string
		url                      string
		rule                     *datastore.Rule
		noCF, routeAll, fallback bool
		wantURL                  string
		want                     Retriever
		wantFallback             bool
		wantSite                 string
	}{
		{name: "a page", url: page, wantURL: page, want: def},
		{name: "a page with the Cloudflare fallback", url: page, fallback: true, wantURL: page, want: def, wantFallback: true},
		{name: "the fallback needs Cloudflare", url: page, fallback: true, noCF: true, wantURL: page, want: def},
		{name: "everything through Cloudflare", url: page, routeAll: true, fallback: true, wantURL: page, want: cf},
		{name: "a rule asking for Cloudflare", url: page, rule: &datastore.Rule{UseCloudflare: true}, wantURL: page, want: cf},
		{name: "a rule asking for the archive wins", url: page, routeAll: true, rule: &datastore.Rule{UseArchive: true, UseCloudflare: true},
			wantURL: page, want: archive},
		{name: "Reddit through Cloudflare from www", url: oldRd, wantURL: wwwRd, want: cf, wantSite: "reddit"},
		{name: "Reddit with a rule without selector", url: oldRd, rule: &datastore.Rule{Domain: "old.reddit.com"}, fallback: true,
			wantURL: wwwRd, want: cf, wantSite: "reddit"},
		{name: "Reddit with a selector rule keeps its host", url: oldRd, rule: &datastore.Rule{Content: ".usertext"},
			wantURL: oldRd, want: cf, wantSite: "reddit"},
		{name: "Reddit without Cloudflare", url: oldRd, noCF: true, wantURL: oldRd, want: def, wantSite: "reddit"},
		{name: "Hacker News directly", url: hnItem, fallback: true, wantURL: hnItem, want: def, wantFallback: true, wantSite: "hackernews"},
		{name: "Hacker News with everything through Cloudflare", url: hnItem, routeAll: true, wantURL: hnItem, want: cf, wantSite: "hackernews"},
		{name: "a Hacker News listing is no item", url: "https://news.ycombinator.com/news", wantURL: "https://news.ycombinator.com/news", want: def},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := UReadability{Retriever: def, Archive: archive, CFRetriever: cf, CFRouteAll: tt.routeAll, CFFallback: tt.fallback}
			if tt.noCF {
				f.CFRetriever = nil
			}
			p := f.plan(tt.url, tt.rule)
			assert.Equal(t, tt.wantURL, p.url)
			assert.Same(t, tt.want, p.retriever)
			assert.Equal(t, tt.wantFallback, p.cfFallback)
			if tt.wantSite == "" {
				assert.Nil(t, p.site)
			} else {
				require.NotNil(t, p.site)
				assert.Equal(t, tt.wantSite, p.site.name())
			}
		})
	}
}

func TestRenderCommentsDepthCap(t *testing.T) {
	// a chain of replies 12 deep, each answering the one before
	var chain comment
	for i := 12; i >= 1; i-- {
		c := comment{head: "c" + string(rune('a'+i-1)), text: "<p>t</p>"}
		if i < 12 {
			c.replies = []comment{chain}
		}
		chain = c
	}
	out := renderComments([]comment{chain})
	depth, deepest := 0, 0
	for _, tag := range strings.SplitAfter(out, ">") {
		switch {
		case strings.HasSuffix(tag, "<blockquote>"):
			depth++
			deepest = max(deepest, depth)
		case strings.HasSuffix(tag, "</blockquote>"):
			depth--
		}
	}
	assert.Equal(t, maxCommentDepth, deepest, "replies nest no deeper than the cap")
	last := -1
	for i := range 12 {
		at := strings.Index(out, "<b>c"+string(rune('a'+i))+"</b>")
		require.GreaterOrEqual(t, at, 0, "every reply stays")
		assert.Greater(t, at, last, "in the order they are read")
		last = at
	}
	assert.NotContains(t, out, "<div></div>")
}

func TestSiteArticleParser(t *testing.T) {
	fixture, err := os.ReadFile("testdata/sites/hackernews/item.html")
	require.NoError(t, err)
	const itemURL = "https://news.ycombinator.com/item?id=100"
	reader := func(body string, rule datastore.Rule) UReadability {
		r := &RetrieverMock{RetrieveFunc: func(_ context.Context, reqURL string) (*RetrieveResult, error) {
			h := make(http.Header)
			h.Set("Content-Type", "text/html; charset=utf-8")
			return &RetrieveResult{Body: []byte(body), URL: reqURL, Header: h}, nil
		}}
		return UReadability{TimeOut: time.Second, SnippetSize: 200, Retriever: r,
			Rules: &mocks.RulesMock{GetFunc: func(context.Context, string) (datastore.Rule, bool) { return rule, rule.Domain != "" }}}
	}
	tests := []struct {
		name, url, body string
		rule            datastore.Rule
		want            string
		comments        bool
	}{
		{name: "the site's code", url: itemURL, body: string(fixture), want: "site:hackernews", comments: true},
		{name: "a rule whose selector finds the article", url: itemURL, body: string(fixture),
			rule: datastore.Rule{Domain: "news.ycombinator.com", Content: ".commtext", Enabled: true}, want: "rule"},
		{name: "a rule whose selector finds nothing falls back to the site's code", url: itemURL, body: string(fixture),
			rule: datastore.Rule{Domain: "news.ycombinator.com", Content: ".no-such-class", Enabled: true}, want: "site:hackernews", comments: true},
		{name: "a page the site's code cannot read goes to readeck", url: itemURL,
			body: `<html><body><article><p>` + strings.Repeat("Some words of an error page. ", 20) + `</p></article></body></html>`, want: "readeck"},
		{name: "a page of pictures only", url: "https://example.com/p",
			body: `<html><body><article><img src="https://example.com/a.png"></article></body></html>`, want: "media-only"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lr := reader(tt.body, tt.rule)
			res, err := lr.Extract(context.Background(), tt.url)
			require.NoError(t, err)
			assert.Equal(t, tt.want, res.Parser)
			if tt.comments {
				assert.Contains(t, res.Rich, "<h2>Comments</h2>")
			}
		})
	}
}

// updateGolden rewrites the expected articles of TestSiteGolden from what the code makes now: go test -run TestSiteGolden -update
var updateGolden = flag.Bool("update", false, "rewrite the expected articles under testdata/sites")

// siteCaseURL is the address each site's cases under testdata/sites were fetched from
var siteCaseURL = map[string]string{
	"reddit":     "https://www.reddit.com/r/testsub/comments/abc123/testing_the_converter/",
	"hackernews": "https://news.ycombinator.com/item?id=100",
}

// TestSiteGolden compares the article each site makes from each page under testdata/sites/<site>/<case>.html with
// <case>.golden.html, the whole of it, so any change to what a site's code makes shows up here
func TestSiteGolden(t *testing.T) {
	pages, err := filepath.Glob("testdata/sites/*/*.html")
	require.NoError(t, err)
	cases := 0
	for _, path := range pages {
		if strings.HasSuffix(path, ".golden.html") {
			continue
		}
		cases++
		name := filepath.Base(filepath.Dir(path))
		t.Run(name+"/"+filepath.Base(path), func(t *testing.T) {
			var s site
			for _, known := range sites {
				if known.name() == name {
					s = known
				}
			}
			require.NotNil(t, s, "testdata/sites/%s names no site", name)
			pageURL, ok := siteCaseURL[name]
			require.True(t, ok, "no address for the cases of %s", name)
			require.True(t, s.match(pageURL))
			body, err := os.ReadFile(path)
			require.NoError(t, err)
			article, _, ok := s.article(string(body), pageURL)
			require.True(t, ok)

			golden := strings.TrimSuffix(path, ".html") + ".golden.html"
			if *updateGolden {
				require.NoError(t, os.WriteFile(golden, []byte(article+"\n"), 0o600))
			}
			want, err := os.ReadFile(golden)
			require.NoError(t, err, "run go test -run TestSiteGolden -update to write it")
			assert.Equal(t, strings.TrimSuffix(string(want), "\n"), article)
		})
	}
	assert.GreaterOrEqual(t, cases, len(sites), "every site has a case")
}
