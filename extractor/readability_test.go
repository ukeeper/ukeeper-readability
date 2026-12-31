package extractor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/text/encoding/charmap"

	"github.com/ukeeper/ukeeper-readability/datastore"
	"github.com/ukeeper/ukeeper-readability/extractor/mocks"
)

func TestExtractURL(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.String() == "/IAvTHr" {
			http.Redirect(w, r, "/2015/11/26/vsiem-mirom-dlia-obshchiei-polzy/", http.StatusFound)
			return
		}
		if r.URL.String() == "/2015/11/26/vsiem-mirom-dlia-obshchiei-polzy/" {
			fh, err := os.Open("testdata/vsiem-mirom-dlia-obshchiei-polzy.html")
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			// test non-standard charset decoding: the header wins over the page's <meta charset=utf-8>
			w.Header().Set("Content-Type", "text/html; charset=windows-1251")
			testHTML, err := io.ReadAll(fh)
			assert.NoError(t, err)
			assert.NoError(t, fh.Close())
			testHTML, err = charmap.Windows1251.NewEncoder().Bytes(testHTML)
			assert.NoError(t, err)
			_, err = w.Write(testHTML)
			assert.NoError(t, err)
			return
		}
		if r.URL.String() == "/bad_body" {
			w.Header().Set("Content-Length", "1") // error on reading body
			return
		}
	}))
	defer ts.Close()

	lr := UReadability{TimeOut: 30 * time.Second, SnippetSize: 200}

	tests := []struct {
		name           string
		url            string
		wantURL        string
		wantTitle      string
		wantContentLen int
		wantErr        bool
	}{
		{
			name:           "full url",
			url:            ts.URL + "/2015/11/26/vsiem-mirom-dlia-obshchiei-polzy/",
			wantURL:        ts.URL + "/2015/11/26/vsiem-mirom-dlia-obshchiei-polzy/",
			wantTitle:      "Всем миром для общей пользы • Umputun тут был",
			wantContentLen: 9703,
			wantErr:        false,
		},
		{
			name:           "short url",
			url:            ts.URL + "/IAvTHr",
			wantURL:        ts.URL + "/2015/11/26/vsiem-mirom-dlia-obshchiei-polzy/",
			wantTitle:      "Всем миром для общей пользы • Umputun тут был",
			wantContentLen: 9703,
			wantErr:        false,
		},
		{
			name:    "bad body",
			url:     ts.URL + "/bad_body",
			wantErr: true,
		},
		{
			name:    "bad url",
			url:     "http://bad_url",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rb, err := lr.Extract(context.Background(), tt.url)

			if tt.wantErr {
				require.Error(t, err)
				assert.Nil(t, rb)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.wantURL, rb.URL)
			assert.Equal(t, tt.wantTitle, rb.Title)
			assert.Len(t, rb.Content, tt.wantContentLen)
		})
	}
}

func TestExtractGeneral(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.String() == "/v48b6Q" {
			http.Redirect(w, r, "/p/2015/11/22/podcast-369/", http.StatusFound)
			return
		}
		if r.URL.String() == "/p/2015/11/22/podcast-369/" {
			fh, err := os.Open("testdata/podcast-369.html")
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			testHTML, err := io.ReadAll(fh)
			assert.NoError(t, err)
			assert.NoError(t, fh.Close())
			_, err = w.Write(testHTML)
			assert.NoError(t, err)
			return
		}
		if r.URL.String() == "/2015/11/26/vsiem-mirom-dlia-obshchiei-polzy/" {
			fh, err := os.Open("testdata/vsiem-mirom-dlia-obshchiei-polzy.html")
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			testHTML, err := io.ReadAll(fh)
			assert.NoError(t, err)
			assert.NoError(t, fh.Close())
			_, err = w.Write(testHTML)
			assert.NoError(t, err)
			return
		}
	}))
	defer ts.Close()

	tsURL, err := url.Parse(ts.URL)
	require.NoError(t, err)

	lr := UReadability{TimeOut: 30 * time.Second, SnippetSize: 200}
	a, err := lr.Extract(context.Background(), ts.URL+"/2015/11/26/vsiem-mirom-dlia-obshchiei-polzy/")
	require.NoError(t, err)
	assert.Equal(t, "Всем миром для общей пользы • Umputun тут был", a.Title)
	assert.Equal(t, ts.URL+"/2015/11/26/vsiem-mirom-dlia-obshchiei-polzy/", a.URL)
	assert.Equal(t, "Не первый раз я практикую идею “а давайте, ребята, сделаем для общего блага …”, и вот опять. В нашем подкасте радио-т есть незаменимый инструмент, позволяющий собирать новости, готовить их к выпуску, ...", a.Excerpt)
	assert.Equal(t, tsURL.Host, a.Domain)

	a, err = lr.Extract(context.Background(), ts.URL+"/v48b6Q")
	require.NoError(t, err)
	assert.Equal(t, "UWP - Выпуск 369", a.Title)
	assert.Equal(t, ts.URL+"/p/2015/11/22/podcast-369/", a.URL)
	assert.Equal(t, "2015-11-22 Нагло ходил в гости. Табличка на двери сработала на 50% Никогда нас школа не хвалила. Девочка осваивает новый прибор. Мое неприятие их логики. И разошлись по будкам … Отбиваюсь от опасных ...", a.Excerpt)
	assert.Equal(t, "https://podcast.umputun.com/images/uwp/uwp369.jpg", a.Image)
	assert.Equal(t, tsURL.Host, a.Domain)
	assert.Len(t, a.AllLinks, 5)
	assert.NotContains(t, a.AllLinks, "https://podcast.umputun.com/p/2015/10/25/podcast-368/", "links to other episodes are not the article")
	assert.Contains(t, a.AllLinks, "https://podcast.umputun.com/media/ump_podcast369.mp3")
	assert.Contains(t, a.AllLinks, "https://podcast.umputun.com/images/uwp/uwp369.jpg")
	log.Printf("links=%v", a.AllLinks)
}

func TestNormalizeLinks(t *testing.T) {
	lr := UReadability{TimeOut: 30 * time.Second, SnippetSize: 200}
	inp := `blah <img src="/aaa.png"/> sdfasd <a href="/blah2/aa.link">something</a> blah33 <img src="//aaa.com/xyz.jpg">xx</img>`
	u, _ := url.Parse("http://ukeeper.com/blah")
	out, links := lr.normalizeLinks(inp, u)
	assert.Equal(t, `blah <img src="http://ukeeper.com/aaa.png"/> sdfasd <a href="http://ukeeper.com/blah2/aa.link">something</a> blah33 <img src="http://aaa.com/xyz.jpg">xx</img>`, out)
	assert.Len(t, links, 3)

	inp = `<body>
		<img class="alignright size-full wp-image-944214 lazyloadableImage lazyLoad-fadeIn" alt="View Page Source" width="308" height="508" data-original="http://cdn1.tnwcdn.com/wp-content/blogs.dir/1/files/2016/01/page-source.jpg" src="http://cdn1.tnwcdn.com/wp-content/blogs.dir/1/files/2016/01/page-source.jpg"></body>`
	_, links = lr.normalizeLinks(inp, u)
	assert.Len(t, links, 1)
	assert.Equal(t, "http://cdn1.tnwcdn.com/wp-content/blogs.dir/1/files/2016/01/page-source.jpg", links[0])
}

func TestNormalizeLinksIssue(t *testing.T) {
	// a relative link that is a prefix of another one ("submodules", "submodules-advanced", "submodules.png") is made
	// absolute on its own, without rewriting part of the longer ones
	page, err := os.ReadFile("testdata/prefix-links.html")
	require.NoError(t, err)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(page)
	}))
	defer ts.Close()

	lr := UReadability{TimeOut: 30 * time.Second, SnippetSize: 200}
	rb, err := lr.Extract(context.Background(), ts.URL+"/book/en/v2/git-tools")
	require.NoError(t, err, "%v", err)
	assert.Contains(t, rb.Rich, `href="`+ts.URL+`/book/en/v2/submodules"`)
	assert.Contains(t, rb.Rich, `href="`+ts.URL+`/book/en/v2/submodules-advanced"`)
	assert.Contains(t, rb.Rich, `href="`+ts.URL+`/book/en/v1/submodules"`)
	assert.Contains(t, rb.Rich, `src="`+ts.URL+`/book/en/v2/submodules.png"`)
	assert.Contains(t, rb.AllLinks, ts.URL+"/book/en/v2/submodules-advanced")
}

func TestExtractByRule(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.String() == "/2015/09/25/poiezdka-s-apple-maps/" {
			fh, err := os.Open("testdata/poiezdka-s-apple-maps.html")
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			testHTML, err := io.ReadAll(fh)
			assert.NoError(t, err)
			assert.NoError(t, fh.Close())
			_, err = w.Write(testHTML)
			assert.NoError(t, err)
			return
		}
	}))
	defer ts.Close()

	lr := UReadability{TimeOut: 30 * time.Second, SnippetSize: 200}

	t.Run("with custom rule", func(t *testing.T) {
		rule := &datastore.Rule{Content: ".content p", Enabled: true}
		res, err := lr.ExtractByRule(context.Background(), ts.URL+"/2015/09/25/poiezdka-s-apple-maps/", rule)
		require.NoError(t, err)
		assert.NotEmpty(t, res.Content)
		assert.NotEmpty(t, res.Rich)
		assert.NotEmpty(t, res.Title)
		assert.Contains(t, res.URL, "/2015/09/25/poiezdka-s-apple-maps/")
	})

	t.Run("without rule falls back to general parser", func(t *testing.T) {
		res, err := lr.ExtractByRule(context.Background(), ts.URL+"/2015/09/25/poiezdka-s-apple-maps/", nil)
		require.NoError(t, err)
		assert.NotEmpty(t, res.Content)
		assert.NotEmpty(t, res.Title)
	})

	t.Run("bad url", func(t *testing.T) {
		rule := &datastore.Rule{Content: "article", Enabled: true}
		res, err := lr.ExtractByRule(context.Background(), "http://bad_url", rule)
		require.Error(t, err)
		assert.Nil(t, res)
	})
}

func TestExtractWithCustomRetriever(t *testing.T) {
	testHTML := `<html><head><title>Test Page</title></head>
<body><article><p>This is the article content from a custom retriever.</p></article></body></html>`

	mockRetriever := &RetrieverMock{
		RetrieveFunc: func(_ context.Context, reqURL string) (*RetrieveResult, error) {
			header := make(http.Header)
			header.Set("Content-Type", "text/html; charset=utf-8")
			return &RetrieveResult{
				Body:   []byte(testHTML),
				URL:    reqURL,
				Header: header,
			}, nil
		},
	}

	lr := UReadability{TimeOut: 30 * time.Second, SnippetSize: 200, Retriever: mockRetriever}
	res, err := lr.Extract(context.Background(), "https://example.com/test-page")
	require.NoError(t, err)

	assert.Equal(t, "Test Page", res.Title)
	assert.Equal(t, "https://example.com/test-page", res.URL)
	assert.Equal(t, "example.com", res.Domain)
	assert.NotEmpty(t, res.Content)
	assert.Contains(t, res.Content, "article content from a custom retriever")

	calls := mockRetriever.RetrieveCalls()
	require.Len(t, calls, 1)
	assert.Equal(t, "https://example.com/test-page", calls[0].URL)
}

func TestPickRetriever(t *testing.T) {
	mkRetriever := func(tag string) *RetrieverMock {
		return &RetrieverMock{
			RetrieveFunc: func(_ context.Context, reqURL string) (*RetrieveResult, error) {
				h := make(http.Header)
				h.Set("Content-Type", "text/html; charset=utf-8")
				return &RetrieveResult{
					Body:   []byte("<html><head><title>" + tag + "</title></head><body><p>body-" + tag + "</p></body></html>"),
					URL:    reqURL,
					Header: h,
				}, nil
			},
		}
	}

	tests := []struct {
		name          string
		cfRouteAll    bool
		useCloudflare bool
		cfConfigured  bool
		wantTag       string
	}{
		{name: "no CF configured uses HTTP", cfConfigured: false, wantTag: "http"},
		{name: "CF configured, no flag uses HTTP", cfConfigured: true, wantTag: "http"},
		{name: "CF configured, rule asks for CF uses CF", cfConfigured: true, useCloudflare: true, wantTag: "cf"},
		{name: "CF configured, route-all uses CF", cfConfigured: true, cfRouteAll: true, wantTag: "cf"},
		{name: "route-all overrides rule flag", cfConfigured: true, cfRouteAll: true, useCloudflare: false, wantTag: "cf"},
		{name: "route-all without CF configured falls back to HTTP", cfConfigured: false, cfRouteAll: true, wantTag: "http"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			httpR := mkRetriever("http")
			var cfR *RetrieverMock
			lr := UReadability{
				TimeOut:     time.Second,
				SnippetSize: 200,
				Retriever:   httpR,
				CFRouteAll:  tt.cfRouteAll,
				Rules: &mocks.RulesMock{
					GetFunc: func(_ context.Context, _ string) (datastore.Rule, bool) {
						return datastore.Rule{Domain: "example.com", UseCloudflare: tt.useCloudflare}, true
					},
				},
			}
			if tt.cfConfigured {
				cfR = mkRetriever("cf")
				lr.CFRetriever = cfR
			}

			_, err := lr.Extract(context.Background(), "https://example.com/page")
			require.NoError(t, err)

			switch tt.wantTag {
			case "http":
				assert.Len(t, httpR.RetrieveCalls(), 1, "http retriever should have been called")
				if cfR != nil {
					assert.Empty(t, cfR.RetrieveCalls(), "cf retriever should not have been called")
				}
			case "cf":
				require.NotNil(t, cfR)
				assert.Len(t, cfR.RetrieveCalls(), 1, "cf retriever should have been called")
				assert.Empty(t, httpR.RetrieveCalls(), "http retriever should not have been called")
			}
		})
	}
}

func TestPickRetrieverNoRules(t *testing.T) {
	httpR := &RetrieverMock{RetrieveFunc: func(_ context.Context, reqURL string) (*RetrieveResult, error) {
		h := make(http.Header)
		h.Set("Content-Type", "text/html; charset=utf-8")
		return &RetrieveResult{Body: []byte("<html><head><title>t</title></head><body>x</body></html>"), URL: reqURL, Header: h}, nil
	}}
	cfR := &RetrieverMock{RetrieveFunc: func(_ context.Context, reqURL string) (*RetrieveResult, error) {
		h := make(http.Header)
		h.Set("Content-Type", "text/html; charset=utf-8")
		return &RetrieveResult{Body: []byte("<html><head><title>t</title></head><body>x</body></html>"), URL: reqURL, Header: h}, nil
	}}
	lr := UReadability{TimeOut: time.Second, SnippetSize: 200, Retriever: httpR, CFRetriever: cfR} // no Rules
	_, err := lr.Extract(context.Background(), "https://example.com/page")
	require.NoError(t, err)
	assert.Len(t, httpR.RetrieveCalls(), 1, "no rules → HTTP path")
	assert.Empty(t, cfR.RetrieveCalls())
}

func TestCFFallback(t *testing.T) {
	page := func(tag string) func(context.Context, string) (*RetrieveResult, error) {
		return func(_ context.Context, reqURL string) (*RetrieveResult, error) {
			h := make(http.Header)
			h.Set("Content-Type", "text/html; charset=utf-8")
			return &RetrieveResult{Body: []byte("<html><head><title>" + tag + "</title></head><body><p>body-" + tag + "</p></body></html>"),
				URL: reqURL, Header: h}, nil
		}
	}
	fail := func(err error) func(context.Context, string) (*RetrieveResult, error) {
		return func(context.Context, string) (*RetrieveResult, error) { return nil, err }
	}
	const pageURL = "https://example.com/page"

	tests := []struct {
		name            string
		fallback        bool
		cfConfigured    bool
		useCloudflare   bool
		httpFn          func(context.Context, string) (*RetrieveResult, error)
		cfFn            func(context.Context, string) (*RetrieveResult, error)
		wantTitle       string // title of the extracted page, empty when an error is expected
		wantCode        int    // TargetStatusError code expected, 0 for another error
		wantErr         string // substring of the error when wantCode is 0
		wantUnavailable bool   // the error wraps ErrUnavailable
		wantHTTPCalls   int
		wantCFCalls     int
	}{
		{name: "403 retried through Cloudflare", fallback: true, cfConfigured: true,
			httpFn: fail(newTargetStatusError(pageURL, 403)), cfFn: page("cf"), wantTitle: "cf", wantHTTPCalls: 1, wantCFCalls: 1},
		{name: "429 retried through Cloudflare", fallback: true, cfConfigured: true,
			httpFn: fail(newTargetStatusError(pageURL, 429)), cfFn: page("cf"), wantTitle: "cf", wantHTTPCalls: 1, wantCFCalls: 1},
		{name: "fallback off keeps the 403", cfConfigured: true,
			httpFn: fail(newTargetStatusError(pageURL, 403)), cfFn: page("cf"), wantCode: 403, wantHTTPCalls: 1},
		{name: "fallback without Cloudflare keeps the 403", fallback: true,
			httpFn: fail(newTargetStatusError(pageURL, 403)), wantCode: 403, wantHTTPCalls: 1},
		{name: "404 not retried", fallback: true, cfConfigured: true,
			httpFn: fail(newTargetStatusError(pageURL, 404)), cfFn: page("cf"), wantCode: 404, wantHTTPCalls: 1},
		{name: "network error not retried", fallback: true, cfConfigured: true,
			httpFn: fail(fmt.Errorf("connection refused")), cfFn: page("cf"), wantErr: "connection refused", wantHTTPCalls: 1},
		{name: "page fetched directly is not retried", fallback: true, cfConfigured: true,
			httpFn: page("http"), cfFn: page("cf"), wantTitle: "http", wantHTTPCalls: 1},
		{name: "status Cloudflare's browser gets is returned", fallback: true, cfConfigured: true,
			httpFn: fail(newTargetStatusError(pageURL, 403)), cfFn: fail(newTargetStatusError(pageURL, 503)),
			wantCode: 503, wantHTTPCalls: 1, wantCFCalls: 1},
		{name: "Cloudflare's own failure returns the original refusal", fallback: true, cfConfigured: true,
			httpFn: fail(newTargetStatusError(pageURL, 403)), cfFn: fail(fmt.Errorf("cloudflare API error: status 401")),
			wantCode: 403, wantHTTPCalls: 1, wantCFCalls: 1},
		{name: "Cloudflare unavailable for now is returned, so the caller asks again", fallback: true, cfConfigured: true,
			httpFn:  fail(newTargetStatusError(pageURL, 403)),
			cfFn:    fail(fmt.Errorf("cloudflare: %w: %w: status 429", ErrUnavailable, errCFRateLimited)),
			wantErr: "unavailable for now", wantUnavailable: true, wantHTTPCalls: 1, wantCFCalls: 1},
		{name: "rule routed to Cloudflare is not fetched twice", fallback: true, cfConfigured: true, useCloudflare: true,
			httpFn: page("http"), cfFn: fail(newTargetStatusError(pageURL, 403)), wantCode: 403, wantCFCalls: 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			httpR := &RetrieverMock{RetrieveFunc: tt.httpFn}
			lr := UReadability{TimeOut: time.Second, SnippetSize: 200, Retriever: httpR, CFFallback: tt.fallback,
				Rules: &mocks.RulesMock{GetFunc: func(context.Context, string) (datastore.Rule, bool) {
					return datastore.Rule{Domain: "example.com", UseCloudflare: tt.useCloudflare}, tt.useCloudflare
				}}}
			cfR := &RetrieverMock{RetrieveFunc: tt.cfFn}
			if tt.cfConfigured {
				lr.CFRetriever = cfR
			}

			res, err := lr.Extract(context.Background(), pageURL)
			assert.Len(t, httpR.RetrieveCalls(), tt.wantHTTPCalls, "direct fetches")
			assert.Len(t, cfR.RetrieveCalls(), tt.wantCFCalls, "Cloudflare fetches")
			if tt.wantTitle != "" {
				require.NoError(t, err)
				assert.Equal(t, tt.wantTitle, res.Title)
				return
			}
			require.Error(t, err)
			assert.Equal(t, tt.wantUnavailable, errors.Is(err, ErrUnavailable), "unavailable for now: %v", err)
			if tt.wantCode == 0 {
				assert.Contains(t, err.Error(), tt.wantErr)
				assert.NotErrorAs(t, err, new(*TargetStatusError), "a busy Cloudflare is not the target's refusal")
				return
			}
			var statusErr *TargetStatusError
			require.ErrorAs(t, err, &statusErr)
			assert.Equal(t, tt.wantCode, statusErr.Code)
		})
	}
}

func TestGetContentCustom(t *testing.T) {
	rule := &datastore.Rule{Content: ".content p"}
	lr := UReadability{TimeOut: 30 * time.Second, SnippetSize: 200}
	httpClient := &http.Client{Timeout: 30 * time.Second}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.String() == "/2015/09/25/poiezdka-s-apple-maps/" {
			fh, err := os.Open("testdata/poiezdka-s-apple-maps.html")
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			testHTML, err := io.ReadAll(fh)
			assert.NoError(t, err)
			assert.NoError(t, fh.Close())
			_, err = w.Write(testHTML)
			assert.NoError(t, err)
			return
		}
	}))
	defer ts.Close()
	resp, err := httpClient.Get(ts.URL + "/2015/09/25/poiezdka-s-apple-maps/")
	require.NoError(t, err)
	defer resp.Body.Close()
	dataBytes, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	body := string(dataBytes)

	content, rich := lr.getContent(context.Background(), body, ts.URL+"/2015/09/25/poiezdka-s-apple-maps/", rule)
	want, err := extractWithSelector(body, rule.Content, rule.Excludes)
	require.NoError(t, err)
	require.NotEmpty(t, want)
	assert.Equal(t, want, content, "the rule's html, not the general parser's")
	assert.Equal(t, want, rich)
}

func TestGetContentSubstackFootnotes(t *testing.T) {
	data, err := os.ReadFile("testdata/substack-footnotes.html")
	require.NoError(t, err)
	lr := UReadability{TimeOut: 30 * time.Second, SnippetSize: 200}

	content, rich := lr.getContent(context.Background(), string(data), "https://www.tracingwoodgrains.com/p/spitting-in-the-face-of-glaude", nil)

	tests := []struct {
		name string
		want string
	}{
		{name: "picture near the top", want: "dcbe4234-eaba-4764-bcb7-dd7a75266657_2880x2160.webp"},
		{name: "picture inside a footnote", want: "f07be936-2f85-4836-997d-dfd60b1c44a3_1416x748.jpeg"},
		{name: "notes heading", want: "<h2>Notes</h2>"},
		{name: "footnote number", want: `id="footnote-1"`},
		{name: "footnote text", want: "Propagating super intelligence to the stars"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Contains(t, rich, tt.want)
		})
	}
	assert.Equal(t, 3, strings.Count(rich, `data-component-name="FootnoteToDOM"`), "every footnote once")
	assert.NotContains(t, rich, "ukeeper-anchor", "no placeholder id left")

	notes := strings.Index(rich, "<h2>Notes</h2>")
	require.Positive(t, notes)
	for i := 1; i <= 3; i++ {
		ref := fmt.Sprintf(`<a class="footnote-anchor" data-component-name="FootnoteAnchorToDOM" href="#footnote-%d" `+
			`id="footnote-anchor-%d" target="_self">%d</a>`, i, i, i)
		assert.Equal(t, 1, strings.Count(rich[:notes], ref), "reference %d in the text, with its class and id", i)
		assert.Contains(t, rich[notes:], fmt.Sprintf(`href="#footnote-anchor-%d" id="footnote-%d"`, i, i),
			"note %d leads back to its reference", i)
	}

	assert.NotContains(t, content, `data-component-name="FootnoteToDOM"`, "the notes are not in the text")
	assert.Equal(t, strings.TrimSuffix(content, "</div>"), rich[:notes], "the article comes first, unchanged")
	assert.Less(t, notes, strings.Index(rich, "f07be936"), "the footnote picture is in the notes")
}

func TestGetContentSubstackReferenceInShortParagraph(t *testing.T) {
	// a short paragraph with a reference before a list that outscores the post body: the paragraph is kept only
	// while the reference adds no link to it
	item := "<li><p>" + strings.Repeat("A long list item that says a lot, with commas, many of them, here. ", 6) + "</p></li>"
	page := `<html><head><title>Post</title></head><body><article class="post"><div class="body markup">` +
		`<p>Here is my short intro.<a class="footnote-anchor" data-component-name="FootnoteAnchorToDOM" ` +
		`href="#footnote-1" id="footnote-anchor-1">1</a> Read on.</p><ul>` + strings.Repeat(item, 10) + `</ul>` +
		`<div class="footnote" data-component-name="FootnoteToDOM"><a class="footnote-number" href="#footnote-anchor-1" ` +
		`id="footnote-1">1</a><div class="footnote-content"><p>The note.</p></div></div></div></article></body></html>`
	lr := UReadability{TimeOut: 30 * time.Second, SnippetSize: 200}
	_, rich := lr.getContent(context.Background(), page, "https://example.substack.com/p/post", nil)
	assert.Contains(t, rich, "Here is my short intro.", "the intro stays in the article")
	assert.Contains(t, rich, `id="footnote-anchor-1">1</a> Read on.`, "with its reference")
}

func TestGetContentSubstackReferenceInOwnParagraph(t *testing.T) {
	// a reference on its own after a figure: its paragraph has no other text, and readeck deletes empty paragraphs
	article := strings.Repeat("The article itself says what it has to say in one paragraph of plain words here. ", 5)
	page := `<html><head><title>Post</title></head><body><article class="post"><div class="body markup"><p>` + article +
		`</p><figure><img src="https://example.com/a.png"></figure><p><a class="footnote-anchor" ` +
		`data-component-name="FootnoteAnchorToDOM" href="#footnote-1" id="footnote-anchor-1">1</a></p><p>` + article + `</p>` +
		`<div class="footnote" data-component-name="FootnoteToDOM"><a class="footnote-number" href="#footnote-anchor-1" ` +
		`id="footnote-1">1</a><div class="footnote-content"><p>The note.</p></div></div></div></article></body></html>`
	lr := UReadability{TimeOut: 30 * time.Second, SnippetSize: 200}
	_, rich := lr.getContent(context.Background(), page, "https://example.substack.com/p/post", nil)
	notes := strings.Index(rich, "<h2>Notes</h2>")
	require.Positive(t, notes)
	assert.Contains(t, rich[:notes], `id="footnote-anchor-1">1</a>`, "the reference the note leads back to")
	assert.NotContains(t, rich, "ukeeper-anchor")
}

func TestGetContentSubstackReferenceEndsShortParagraph(t *testing.T) {
	// readeck keeps a short paragraph next to the article only when its text ends a sentence; here the reference
	// comes after the full stop
	item := "<li><p>" + strings.Repeat("A long list item that says a lot, with commas, many of them, here. ", 6) + "</p></li>"
	page := `<html><head><title>Post</title></head><body><article class="post"><div class="body markup">` +
		`<p>Here is my short intro.<a class="footnote-anchor" data-component-name="FootnoteAnchorToDOM" ` +
		`href="#footnote-1" id="footnote-anchor-1">1</a></p><ul>` + strings.Repeat(item, 10) + `</ul>` +
		`<div class="footnote" data-component-name="FootnoteToDOM"><a class="footnote-number" href="#footnote-anchor-1" ` +
		`id="footnote-1">1</a><div class="footnote-content"><p>The note.</p></div></div></div></article></body></html>`
	lr := UReadability{TimeOut: 30 * time.Second, SnippetSize: 200}
	_, rich := lr.getContent(context.Background(), page, "https://example.substack.com/p/post", nil)
	assert.Contains(t, rich, `Here is my short intro.<a class="footnote-anchor"`, "the intro stays, with its reference")
}

func TestGetContentSubstackShortPost(t *testing.T) {
	page := `<html><head><title>Post</title></head><body><div class="newsletter"><p>Subscribe, now.</p></div>` +
		`<article class="post"><div class="body markup"><p>Red, tan, blue, gold, X.<a class="footnote-anchor" ` +
		`data-component-name="FootnoteAnchorToDOM" href="#footnote-1" id="footnote-anchor-1">1</a> End.</p>` +
		`<div class="footnote" data-component-name="FootnoteToDOM"><a class="footnote-number" href="#footnote-anchor-1" ` +
		`id="footnote-1">1</a><div class="footnote-content"><p>The note.</p></div></div></div></article></body></html>`
	lr := UReadability{TimeOut: 30 * time.Second, SnippetSize: 200}
	content, rich := lr.getContent(context.Background(), page, "https://example.substack.com/p/post", nil)
	assert.Contains(t, content, `Red, tan, blue, gold, X.<a class="footnote-anchor" data-component-name="FootnoteAnchorToDOM" `+
		`href="#footnote-1" id="footnote-anchor-1">1</a> End.`, "the text keeps its reference")
	assert.NotContains(t, content, "The note.")
	assert.Equal(t, appendSubstackFootnotes(page, content), rich, "rich is the article with the notes appended")
	assert.Equal(t, 1, strings.Count(rich, "The note."))
}

func TestGetContentKeepsHeadingsNamedAsFurniture(t *testing.T) {
	para := func(s string) string {
		return "<p>" + strings.Repeat(s+" is a sentence of the article, long enough for readeck to score it. ", 4) + "</p>"
	}
	page := `<html><head><title>Post</title></head><body><header class="site-header"><a href="/">Home</a></header>` +
		`<article><div class="body markup">` + para("First") +
		`<h2 class="header-anchor-post"><span>Cloud agents</span><div class="header-anchor-parent">` +
		`<div class="header-anchor" id="section-cloud"></div><button aria-label="Link">#</button></div></h2>` +
		para("Second") + `<h3 class="block-header">Harnesses</h3>` + para("Third") +
		`<figure class="block-wrapper block-wrapper--header"><div class="block-wrapper__content"><h2>Monopoly</h2>` +
		`</div></figure>` + para("Fourth") + `</div></article></body></html>`
	lr := UReadability{TimeOut: 30 * time.Second, SnippetSize: 200}
	_, rich := lr.getContent(context.Background(), page, "https://example.substack.com/p/post", nil)
	assert.Regexp(t, `<h2[^>]*>\s*<span>Cloud agents</span>`, rich, "a heading with a header class stays")
	assert.Regexp(t, `<h3[^>]*>Harnesses</h3>`, rich, "a block-header heading stays")
	assert.Contains(t, rich, "Third is a sentence")
	assert.Contains(t, rich, "<h2>Monopoly</h2>", "a heading in a wrapper with a header class stays")
	assert.NotContains(t, rich, ">Home<", "the site header still goes")
}

func TestGetContentSkipsClosedDialogs(t *testing.T) {
	para := func(s string) string {
		return "<p>" + strings.Repeat(s+" is a sentence of the tutorial, long enough for readeck to score it. ", 4) + "</p>"
	}
	page := `<html><head><title>Tutorial</title></head><body><header class="site-header"><nav><a href="/">Home</a>` +
		`<a href="/pricing">Pricing</a></nav></header><dialog><h3>How to write tutorials</h3>` + para("Help") + para("Sync") +
		`</dialog><main><div class="flex grow min-h-[calc(100vh-var(--site-header-height))] ` +
		`overflow-hidden"><article class="flex grow"><div class="prose overflow-hidden prose-h2:scroll-mt-[4.5rem]">` +
		para("First") + para("Second") + para("Third") + `</div></article></div></main></body></html>`
	lr := UReadability{TimeOut: 30 * time.Second, SnippetSize: 200}
	_, rich := lr.getContent(context.Background(), page, "https://labs.example.com/tutorials/one", nil)
	assert.Contains(t, rich, "First is a sentence", "the article stays when a closed dialog holds more text than the rest of the page")
	assert.Contains(t, rich, "Third is a sentence")
	assert.NotContains(t, rich, "Pricing", "the site header still goes")
	assert.NotContains(t, rich, "Help is a sentence", "the dialog is not the article")
}

func TestSubstackFootnoteAnchors(t *testing.T) {
	t.Run("page without references is not touched", func(t *testing.T) {
		body := `<html><body><a class="footnote-anchor" id="footnote-anchor-1">1</a></body></html>`
		got, anchors := hideSubstackFootnoteAnchors(body)
		assert.Equal(t, body, got)
		assert.Empty(t, anchors)
	})
	t.Run("reference is cleaned of scripts", func(t *testing.T) {
		_, anchors := hideSubstackFootnoteAnchors(`<p>a<a data-component-name="FootnoteAnchorToDOM" href="#footnote-1">` +
			`1<script>alert(1)</script><style>p{}</style><noscript>x</noscript></a></p>`)
		assert.Equal(t, []string{`<a data-component-name="FootnoteAnchorToDOM" href="#footnote-1">1</a>`}, anchors)
	})
	t.Run("hidden and restored", func(t *testing.T) {
		ref1 := `<a class="footnote-anchor" data-component-name="FootnoteAnchorToDOM" href="#footnote-1" id="footnote-anchor-1">1</a>`
		ref2 := `<a data-component-name="FootnoteAnchorToDOM" href="#footnote-2" id="footnote-anchor-2">2</a>`
		got, anchors := hideSubstackFootnoteAnchors(`<p>a` + ref1 + `b` + ref2 + `</p>`)
		assert.Equal(t, []string{ref1, ref2}, anchors)
		assert.Contains(t, got, `<p>a<span id="ukeeper-anchor-0">.</span>b<span id="ukeeper-anchor-1">.</span></p>`)
		assert.NotContains(t, got, "<a", "no link left for readeck to score")
		rich := `<div><span data-x="1" id="ukeeper-anchor-1">.</span><p>x<span id="ukeeper-anchor-0">.</span>` +
			`<span id="ukeeper-anchor-1">.</span></p></div>`
		assert.Equal(t, `<div><span data-x="1" id="ukeeper-anchor-1">.</span><p>x`+ref1+ref2+`</p></div>`,
			restoreSubstackFootnoteAnchors(rich, anchors), "only the placeholders themselves are replaced")
	})
}

func TestGetContentSubstackLongFootnote(t *testing.T) {
	sentence := "This sentence is part of a long footnote, and it has commas, many of them, to score well. "
	article := strings.Repeat("The article itself says what it has to say in one paragraph of plain words here. ", 5)
	page := `<html><head><title>Post</title></head><body><div class="navbar"><a href="/">Home</a></div>
<article class="post"><div class="available-content"><div class="body markup"><p>` + article + `</p>
<div class="footnote" data-component-name="FootnoteToDOM"><a id="footnote-1" href="#footnote-anchor-1" class="footnote-number">1</a>
<div class="footnote-content">` + strings.Repeat("<p>"+strings.Repeat(sentence, 4)+"</p>", 8) + `</div></div>
</div></div></article></body></html>`
	lr := UReadability{TimeOut: 30 * time.Second, SnippetSize: 200}

	content, rich := lr.getContent(context.Background(), page, "https://example.substack.com/p/post", nil)
	notes := strings.Index(rich, "<h2>Notes</h2>")
	require.Positive(t, notes)
	assert.Contains(t, rich[:notes], "The article itself says", "the post body is the article")
	assert.NotContains(t, rich[:notes], "part of a long footnote", "the footnote is not the article")
	assert.Contains(t, rich[notes:], "part of a long footnote", "the footnote is in the notes")
	assert.Contains(t, content, "The article itself says")
	assert.NotContains(t, content, "part of a long footnote")
}

func TestGetContentWithoutSubstackFootnotes(t *testing.T) {
	files, err := filepath.Glob("testdata/*.html")
	require.NoError(t, err)
	lr := UReadability{TimeOut: 30 * time.Second, SnippetSize: 200}
	for _, f := range files {
		if strings.HasPrefix(filepath.Base(f), "substack-") {
			continue
		}
		t.Run(filepath.Base(f), func(t *testing.T) {
			data, err := os.ReadFile(f)
			require.NoError(t, err)
			content, rich := lr.getContent(context.Background(), string(data), "http://example.com/p", nil)
			want, _, ok := readeckArticle(string(data), "http://example.com/p")
			require.True(t, ok)
			assert.Equal(t, want, content)
			assert.Equal(t, want, rich)
		})
	}
}

func TestGetContentShowsHiddenArticle(t *testing.T) {
	// the article is hidden until a script shows it; readeck skips hidden elements and finds nothing
	text := strings.Repeat("Words of the article, with commas, many of them. ", 20)
	lr := UReadability{TimeOut: 30 * time.Second, SnippetSize: 200}
	for _, wrapper := range []string{`<div style="visibility:hidden">`, `<div style="opacity:0; DISPLAY: none">`,
		`<div hidden>`, `<div aria-hidden="true">`} {
		t.Run(wrapper, func(t *testing.T) {
			page := `<html><body>` + wrapper + `<article><p>` + text + `</p></article></div></body></html>`
			_, _, ok := readeckArticle(page, "http://example.com/p")
			require.False(t, ok, "readeck alone finds no article")
			content, rich := lr.getContent(context.Background(), page, "http://example.com/p", nil)
			assert.Contains(t, content, "Words of the article")
			assert.Equal(t, content, rich)
		})
	}
}

func TestParseNoArticle(t *testing.T) {
	// a page without an article gives empty content, and the response still carries the page's title
	f := UReadability{TimeOut: 30 * time.Second, SnippetSize: 200}
	rb, err := f.parse(context.Background(), "http://example.com/p", `<html><head><title>T</title></head><body></body></html>`,
		&Response{URL: "http://example.com/p"}, nil, "")
	require.NoError(t, err)
	assert.Equal(t, "T", rb.Title)
	assert.Empty(t, rb.Content)
	assert.Empty(t, rb.Rich)
}

func TestParseMediaOnlyPage(t *testing.T) {
	// a photo post without text: readeck finds no article, and the picture is still the page's content
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("not really a picture"))
	}))
	defer ts.Close()
	f := UReadability{TimeOut: 30 * time.Second, SnippetSize: 200}
	page := `<html><head><title>Photo</title><script>track()</script></head><body><article><img src="/photo.jpg" ` +
		`srcset="/photo-2x.jpg 2x"><video poster="/poster.jpg" src="/clip.mp4"></video><script>more()</script></article>` +
		`</body></html>`
	rb, err := f.parse(context.Background(), ts.URL+"/p", page, &Response{URL: ts.URL + "/p"}, nil, "")
	require.NoError(t, err)
	assert.Empty(t, rb.Content)
	assert.Contains(t, rb.Rich, ts.URL+"/photo.jpg")
	assert.Contains(t, rb.Rich, `srcset="`+ts.URL+`/photo-2x.jpg 2x"`, "srcset resolved")
	assert.Contains(t, rb.Rich, `poster="`+ts.URL+`/poster.jpg"`, "poster resolved")
	assert.NotContains(t, rb.Rich, "track()")
	assert.NotContains(t, rb.Rich, "more()")

	// readeck leaves out a heading close to the title, by words, and a footer and a button, and then finds no text
	page = `<html><head><title>Photo 12</title><meta property="og:title" content="Sunset over the bay"></head><body>` +
		"<article><h1>Sunset over\n\tthe bay!</h1>" + `<img src="/photo.jpg"><button>Share</button></article>` +
		`<footer><p>(c) 2026 Example</p></footer></body></html>`
	rb, err = f.parse(context.Background(), ts.URL+"/p", page, &Response{URL: ts.URL + "/p"}, nil, "")
	require.NoError(t, err)
	assert.Contains(t, rb.Rich, ts.URL+"/photo.jpg", "the picture of a post whose only text repeats its title")
}

func TestMediaOnly(t *testing.T) {
	tests := []struct{ name, body, want string }{
		{name: "picture without text", body: `<html><body><div><img src="/a.png"></div></body></html>`,
			want: `<div><div><img src="/a.png"/></div></div>`},
		{name: "the article element when there is one", body: `<html><body><img src="/logo.png"><article>` +
			`<video src="/v.mp4"></video></article></body></html>`, want: `<div><video src="/v.mp4"></video></div>`},
		{name: "text readeck left out stays", body: `<html><body><img src="/a.png"><footer>(c) 2026</footer></body></html>`,
			want: `<div><img src="/a.png"/><footer>(c) 2026</footer></div>`},
		{name: "svg icons only", body: `<html><body><svg viewBox="0 0 1 1"><path d="M0 0"></path></svg><p>Allow cookies?</p></body></html>`},
		{name: "nothing", body: `<html><body></body></html>`},
		{name: "srcset and poster resolved", body: `<html><body><picture><source srcset="/large.webp 2x, small.webp 1x">` +
			`<img src="/a.png" srcset="/cdn-cgi/image/width=640,quality=75/a.png 640w,/a.png 1200w"></picture>` +
			`<video poster="poster.jpg" src="/v.mp4"></video></body></html>`,
			want: `<div><picture><source srcset="https://example.com/large.webp 2x, https://example.com/post/small.webp 1x"/>` +
				`<img src="/a.png" srcset="https://example.com/cdn-cgi/image/width=640,quality=75/a.png 640w, ` +
				`https://example.com/a.png 1200w"/></picture><video poster="https://example.com/post/poster.jpg" ` +
				`src="/v.mp4"></video></div>`},
		{name: "empty poster stays empty", body: `<html><body><video poster="" src="/v.mp4"></video></body></html>`,
			want: `<div><video poster="" src="/v.mp4"></video></div>`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, mediaOnly(tt.body, "https://example.com/post/"))
		})
	}
}

func TestResolveSrcset(t *testing.T) {
	base, err := url.Parse("https://example.com/post/")
	require.NoError(t, err)
	tests := []struct{ srcset, want string }{
		{"a.jpg", "https://example.com/post/a.jpg"},
		{"/a.jpg 1x, /b.jpg 2x", "https://example.com/a.jpg 1x, https://example.com/b.jpg 2x"},
		{"/a.jpg, /b.jpg", "https://example.com/a.jpg, https://example.com/b.jpg"},
		{"/w=1,q=2/a.jpg 640w, https://cdn.example.org/b.jpg 1280w",
			"https://example.com/w=1,q=2/a.jpg 640w, https://cdn.example.org/b.jpg 1280w"},
		{"", ""},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, resolveSrcset(base, tt.srcset), tt.srcset)
	}
}

func TestAppendSubstackFootnotes(t *testing.T) {
	note := `<div class="footnote" data-component-name="FootnoteToDOM"><a class="footnote-number" id="footnote-1">1</a>` +
		`<div class="footnote-content"><p>Note text.</p><script>track()</script></div></div>`
	page := `<html><body><div class="body markup"><p>Article.</p>` + note + `</div></body></html>`
	tests := []struct {
		name, body, rich, want string
	}{
		{name: "page without footnotes", body: `<html><body><div class="footer">x</div></body></html>`,
			rich: "<div><p>Article.</p></div>", want: "<div><p>Article.</p></div>"},
		{name: "notes appended inside the article, without scripts", body: page, rich: "<div><p>Article.</p></div>",
			want: `<div><p>Article.</p><h2>Notes</h2><div class="footnote" data-component-name="FootnoteToDOM">` +
				`<a class="footnote-number" id="footnote-1">1</a><div class="footnote-content"><p>Note text.</p></div></div></div>`},
		{name: "rich already holds the notes", body: page, rich: "<div>" + note + "</div>", want: "<div>" + note + "</div>"},
		{name: "a lookalike class is not a footnote", body: `<html><body><div class="footnote">x</div></body></html>` +
			`<!-- data-component-name="FootnoteToDOM" -->`, rich: "<div></div>", want: "<div></div>"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, appendSubstackFootnotes(tt.body, tt.rich))
		})
	}
}

func TestParseByRuleText(t *testing.T) {
	f := &UReadability{TimeOut: time.Second, SnippetSize: 200}
	tests := []struct {
		name, article, selector, want string
	}{
		{name: "escaped markup in the article stays text", selector: "article",
			article: "<p>Use the &lt;script&gt; tag to load code, and &lt;b&gt; for bold.</p><p>Then more words.</p>",
			want:    "Use the <script> tag to load code, and <b> for bold. Then more words."},
		{name: "separate matches do not run together", selector: "article p",
			article: "<p>Part 1</p><p>results</p>", want: "Part 1 results"},
		{name: "heading wrapped across lines still loses the title", selector: "article",
			article: "<h1>\n\t\tPost\n\t\ttitle\n\t</h1><p>Body text here.</p>", want: "Body text here."},
		{name: "iframe fallback markup left out", selector: "article",
			article: `<p>Before</p><iframe src="https://x"><p>No iframes.</p></iframe><noembed><b>x</b></noembed><p>After</p>`,
			want:    "Before After"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			page := "<html><head><title>Post title</title></head><body><nav>menu</nav><article>" + tt.article + "</article></body></html>"
			rule := &datastore.Rule{Content: tt.selector}
			rb, err := f.parse(context.Background(), "https://example.com/a", page, &Response{URL: "https://example.com/a"}, rule, "")
			require.NoError(t, err)
			assert.Equal(t, tt.want, rb.Content)
		})
	}
}

func TestMetaImage(t *testing.T) {
	base, err := url.Parse("https://example.com/blog/post")
	require.NoError(t, err)
	tests := []struct {
		name string
		head string
		want string
	}{
		{name: "og:image", head: `<meta property="og:image" content="https://cdn.example.com/a.png">`,
			want: "https://cdn.example.com/a.png"},
		{name: "relative og:image resolved against the page", head: `<meta property="og:image" content="/img/a.png">`,
			want: "https://example.com/img/a.png"},
		{name: "content before property", head: `<meta content="https://cdn.example.com/b.png" property="og:image">`,
			want: "https://cdn.example.com/b.png"},
		{name: "og:image wins over twitter:image",
			head: `<meta name="twitter:image" content="https://x.example.com/t.png"><meta property="og:image" content="https://x.example.com/o.png">`,
			want: "https://x.example.com/o.png"},
		{name: "og:image declared with name", head: `<meta name="og:image" content="https://x.example.com/n.png">`,
			want: "https://x.example.com/n.png"},
		{name: "twitter:image when og:image is missing", head: `<meta name="twitter:image" content="https://x.example.com/t.png">`,
			want: "https://x.example.com/t.png"},
		{name: "link image_src", head: `<link rel="image_src" href="pic.jpg">`, want: "https://example.com/blog/pic.jpg"},
		{name: "image_src among other rel values", head: `<link rel="apple-touch-icon image_src" href="/pic.jpg">`,
			want: "https://example.com/pic.jpg"},
		{name: "empty and non-http values skipped",
			head: `<meta property="og:image" content=" "><meta property="og:image" content="data:image/png;base64,AAAA">` +
				`<meta name="twitter:image" content="https://x.example.com/t.png">`,
			want: "https://x.example.com/t.png"},
		{name: "nothing declared", head: `<meta name="description" content="x">`, want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			doc, err := goquery.NewDocumentFromReader(strings.NewReader("<html><head>" + tt.head + "</head><body></body></html>"))
			require.NoError(t, err)
			assert.Equal(t, tt.want, metaImage(doc, base))
		})
	}
}

func TestParseByRuleKeepsMediaOnlyMatch(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("not really a picture"))
	}))
	defer ts.Close()
	f := &UReadability{TimeOut: time.Second, SnippetSize: 200}
	sidebar := strings.Repeat("Subscribe to our newsletter, with commas, and more words to make a long paragraph. ", 20)
	for _, media := range []string{`<img src="` + ts.URL + `/photo.jpg">`, `<iframe src="` + ts.URL + `/embed"></iframe>`} {
		page := "<html><head><title>Post title</title></head><body><aside><p>" + sidebar + "</p></aside>" +
			`<div class="post">` + media + "</div></body></html>"
		rb, err := f.parse(context.Background(), "https://example.com/a", page, &Response{URL: "https://example.com/a"},
			&datastore.Rule{Content: ".post"}, "")
		require.NoError(t, err)
		assert.NotContains(t, rb.Rich, "Subscribe", "the rule's match, not the general parser's choice")
		assert.Contains(t, rb.Rich, ts.URL)
	}
}

func TestParseTitleWhiteSpace(t *testing.T) {
	const page = "<html><head><title>\n    A title\n  in&nbsp;two lines\t</title></head><body><div class=\"post\">" +
		"<h1>A title in&nbsp;two\nlines</h1><p>The text.</p></div></body></html>"
	f := &UReadability{TimeOut: time.Second, SnippetSize: 200}
	rb, err := f.parse(context.Background(), "https://example.com/a", page, &Response{URL: "https://example.com/a"},
		&datastore.Rule{Content: ".post"}, "")
	require.NoError(t, err)
	assert.Equal(t, "A title in\u00a0two lines", rb.Title)
	assert.Equal(t, "The text.", rb.Content, "the heading that repeats the title is taken out")
}

func TestParseByRuleFallsBackOnEmptyMatch(t *testing.T) {
	f := &UReadability{TimeOut: time.Second, SnippetSize: 200}
	paragraph := strings.Repeat("This paragraph is long enough, with commas, to be taken as the article body. ", 20)
	page := "<html><head><title>Post title</title></head><body><div class=\"slot\">\n<!-- placeholder -->\n</div>" +
		"<article><p>" + paragraph + "</p></article></body></html>"
	rb, err := f.parse(context.Background(), "https://example.com/a", page, &Response{URL: "https://example.com/a"},
		&datastore.Rule{Content: ".slot"}, "")
	require.NoError(t, err)
	assert.Contains(t, rb.Content, "This paragraph is long enough")
}

func TestParseLeadImage(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("not really a png"))
	}))
	defer ts.Close()

	paragraph := strings.Repeat("This paragraph is long enough, with commas, to be taken as the article body. ", 20)
	page := func(bodyImg string) string {
		return `<html><head><title>Post</title><meta property="og:image" content="/og.png"></head><body>` +
			`<div class="nav">menu</div><article><p>` + paragraph + `</p>` + bodyImg + `<p>` + paragraph + `</p></article></body></html>`
	}
	f := &UReadability{TimeOut: time.Second, SnippetSize: 200}

	t.Run("og:image when the article has no picture", func(t *testing.T) {
		rb, err := f.parse(context.Background(), ts.URL+"/post", page(""), &Response{URL: ts.URL + "/post"}, nil, "")
		require.NoError(t, err)
		assert.Equal(t, ts.URL+"/og.png", rb.Image)
		assert.Empty(t, rb.AllImages)
	})
	t.Run("relative og:image resolved against the final URL after a redirect", func(t *testing.T) {
		rb, err := f.parse(context.Background(), ts.URL+"/short", strings.Replace(page(""), `content="/og.png"`, `content="og.png"`, 1),
			&Response{URL: ts.URL + "/blog/post"}, nil, "")
		require.NoError(t, err)
		assert.Equal(t, ts.URL+"/blog/og.png", rb.Image)
	})
	t.Run("data: placeholder in the article does not hide og:image", func(t *testing.T) {
		rb, err := f.parse(context.Background(), ts.URL+"/post",
			page(`<img src="data:image/gif;base64,R0lGODlhAQABAIAAAAAAAP///yH5BAEAAAAALAAAAAABAAEAAAIBRAA7">`),
			&Response{URL: ts.URL + "/post"}, nil, "")
		require.NoError(t, err)
		assert.Equal(t, ts.URL+"/og.png", rb.Image)
		assert.Empty(t, rb.AllImages)
	})
	t.Run("picture in the article wins over og:image", func(t *testing.T) {
		rb, err := f.parse(context.Background(), ts.URL+"/post", page(`<img src="`+ts.URL+`/body.png">`), &Response{URL: ts.URL + "/post"}, nil, "")
		require.NoError(t, err)
		assert.Equal(t, ts.URL+"/body.png", rb.Image)
		assert.Equal(t, ts.URL+"/og.png", rb.PageImage, "the page's own picture is given apart")
	})
	t.Run("no page image without og:image", func(t *testing.T) {
		rb, err := f.parse(context.Background(), ts.URL+"/post", strings.Replace(page(`<img src="`+ts.URL+`/body.png">`),
			`<meta property="og:image" content="/og.png">`, "", 1), &Response{URL: ts.URL + "/post"}, nil, "")
		require.NoError(t, err)
		assert.Equal(t, ts.URL+"/body.png", rb.Image)
		assert.Empty(t, rb.PageImage, "the article's picture is not the page's own")
	})
}

func TestParseGeneralKeepsUTF8(t *testing.T) {
	// a utf-8 page with few non-ascii characters, which a charset guess on the bytes takes for windows-1252
	page := `<html><head><meta charset="utf-8"><title>Town</title></head><body><article><p>` +
		strings.Repeat("The council met on Tuesday to discuss the new library, the park and the roads near the school. ", 3) +
		`The café is in the centre of the town.</p></article></body></html>`
	f := UReadability{TimeOut: 30 * time.Second, SnippetSize: 200}
	rb, err := f.parse(context.Background(), "https://example.com/a", page, &Response{URL: "https://example.com/a"}, nil, "")
	require.NoError(t, err)
	assert.Contains(t, rb.Content, "The café is in the centre of the town.")
	assert.Contains(t, rb.Rich, "The café is in the centre of the town.")
}

func TestParseGeneralResolvesSrcsetAndPoster(t *testing.T) {
	text := strings.Repeat("Words of the article, with commas, many of them. ", 20)
	page := `<html><body><article><p>` + text + `</p><img src="/a.png" srcset="/a.png 1x, /b.png 2x">` +
		`<p>` + text + `</p><video src="/v.mp4" poster="/poster.webp"></video><p>` + text + `</p></article></body></html>`
	f := UReadability{TimeOut: 30 * time.Second, SnippetSize: 200}
	// the page was reached by a redirect: links resolve against the final URL, not the requested one
	rb, err := f.parse(context.Background(), "https://short.example/x", page, &Response{URL: "https://example.com/post/"}, nil, "")
	require.NoError(t, err)
	assert.Contains(t, rb.Rich, `srcset="https://example.com/a.png 1x, https://example.com/b.png 2x"`)
	assert.Contains(t, rb.Rich, `poster="https://example.com/poster.webp"`)
}

func TestParseGeneralKeepsTitleWordsInBody(t *testing.T) {
	text := strings.Repeat("Words of the article, with commas, many of them. ", 20)
	page := `<html><head><title>IBM Bob</title></head><body><article><h2>Welcome to IBM Bob: your partner</h2><p>` +
		text + `</p><p>` + text + `</p></article></body></html>`
	f := UReadability{TimeOut: 30 * time.Second, SnippetSize: 200}
	rb, err := f.parse(context.Background(), "https://example.com/a", page, &Response{URL: "https://example.com/a"}, nil, "")
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(rb.Rich, readeckWrapper), "readeck gave the article")
	assert.Contains(t, rb.Content, "Welcome to IBM Bob: your partner")
	assert.True(t, strings.HasPrefix(rb.Excerpt, "Welcome to IBM Bob: your partner"), rb.Excerpt)
}

func TestGetContentHiddenArticleBehindPlaceholder(t *testing.T) {
	// a streamed page: the article waits in a hidden block for a script, and only a one-letter placeholder shows
	text := strings.Repeat("Words of the article, with commas, many of them. ", 20)
	page := `<html><body><template id="B:0"></template><div style="opacity:0.001;position:absolute">x</div>` +
		`<div hidden id="S:2"><article><p>` + text + `</p><p>` + text + `</p></article></div></body></html>`
	lr := UReadability{TimeOut: 30 * time.Second, SnippetSize: 200}
	content, rich := lr.getContent(context.Background(), page, "http://example.com/p", nil)
	assert.Contains(t, content, "Words of the article")
	assert.Contains(t, rich, "Words of the article")
}

func TestGetContentKeepsShortReadeckArticle(t *testing.T) {
	page := `<html><body><nav><a href="/">Home</a></nav><article><p>One short note, and that is all.</p></article></body></html>`
	lr := UReadability{TimeOut: 30 * time.Second, SnippetSize: 200}
	content, rich := lr.getContent(context.Background(), page, "http://example.com/p", nil)
	assert.True(t, strings.HasPrefix(rich, readeckWrapper), "readeck's article: showing hidden elements adds no text")
	assert.Equal(t, rich, content)
	assert.Contains(t, rich, "One short note, and that is all.")
}

func TestTextLen(t *testing.T) {
	assert.Equal(t, 0, textLen(""))
	assert.Equal(t, 7, textLen("<div>\n    <p>\n      one two\n    </p>\n    <br>\n</div>"), "markup whitespace counts as nothing")
	assert.Equal(t, 7, textLen("<p>one</p><p>two</p>"), "text of two blocks with one space between")
	assert.Equal(t, 4, textLen("<p>café</p>"), "characters, not bytes")
}

func TestGetContentShowsAriaHiddenParagraphs(t *testing.T) {
	// the site hides most paragraphs from screen readers until a script runs; they are still the article
	visible := strings.Repeat("The first paragraph is shown, with commas, many of them. ", 8)
	hidden := strings.Repeat("A later paragraph waits for a script, with commas, many of them. ", 8)
	page := `<html><body><article><p>` + visible + `</p><p aria-hidden="true" class="kiosq-b">` + hidden +
		`</p><p aria-hidden="true" class="kiosq-b">` + hidden + `</p></article></body></html>`
	lr := UReadability{TimeOut: 30 * time.Second, SnippetSize: 200}
	_, rich := lr.getContent(context.Background(), page, "http://example.com/p", nil)
	assert.True(t, strings.HasPrefix(rich, readeckWrapper), "readeck's article")
	assert.Contains(t, rich, "A later paragraph waits for a script")
}

func TestGetContentKeepsMediaParagraphs(t *testing.T) {
	text := strings.Repeat("Words of the article, with commas, many of them. ", 10)
	page := `<html><body><article><p>` + text + `</p><p><video src="https://example.com/a.mp4" controls><br>
</video></p><p>` + text + `</p><p><audio src="https://example.com/a.mp3" controls>Your browser cannot play this.</audio></p><p>` + text +
		`</p><div class="media"><figure><div class="frame"><video src="https://example.com/b.mp4"></video></div></figure></div><p>` +
		text + `</p><p>Text with a clip <video src="https://example.com/c.mp4"></video> in the middle of it.</p></article></body></html>`
	lr := UReadability{TimeOut: 30 * time.Second, SnippetSize: 200}
	_, rich := lr.getContent(context.Background(), page, "http://example.com/p", nil)
	assert.True(t, strings.HasPrefix(rich, readeckWrapper), "readeck's article")
	assert.Contains(t, rich, `src="https://example.com/a.mp4"`)
	assert.Contains(t, rich, `src="https://example.com/a.mp3"`)
	assert.Contains(t, rich, `src="https://example.com/b.mp4"`, "video in text-less divs")
	assert.Contains(t, rich, "<p>Text with a clip", "a paragraph with text stays a paragraph")
}

func TestGetContentKeepsEmbeds(t *testing.T) {
	text := strings.Repeat("Words of the article, with commas, many of them. ", 10)
	page := `<html><body><article><p>` + text + `</p>` +
		`<div class="embed"><div class="frame"><iframe src="//embeds.example.com/chart?id=1"></iframe></div></div><p>` + text +
		`</p><figure><iframe src="/demos/game.html" aria-hidden="true" title="Game"></iframe><figcaption>The game</figcaption>` +
		`</figure><p>` + text + `</p><section class="embed-widget embedWidget embed-widget--medium">` +
		`<div class="embed-widget__use-presentation embed-widget__iframely-tiktok"><div><div class="iframely-tiktok iframely-app ` +
		`iframely-embed"><div class="iframely-responsive"><iframe allowfullscreen src="//iframe.example.com/OUsXa7yp" ` +
		`title="A clip"></iframe></div></div></div></div></section><p>` + text + `</p></article></body></html>`
	lr := UReadability{TimeOut: 30 * time.Second, SnippetSize: 200}
	_, rich := lr.getContent(context.Background(), page, "https://example.com/post/", nil)
	assert.True(t, strings.HasPrefix(rich, readeckWrapper), "readeck's article")
	assert.Contains(t, rich, "embeds.example.com/chart?id=1", "an embed of a site readeck does not know, in text-less divs")
	assert.Contains(t, rich, `src="/demos/game.html"`, "an embed hidden from screen readers, with a relative address")
	assert.Contains(t, rich, "iframe.example.com/OUsXa7yp", "an embed in a section of text-less divs")
}

func TestGetContentKeepsButtonPictures(t *testing.T) {
	// readeck deletes buttons, and some sites put a picture in a button that opens it full size
	text := strings.Repeat("Words of the article, with commas, many of them. ", 10)
	page := `<html><body><article><p>` + text + `</p><figure><button aria-label="Expand image" class="zoom">` +
		`<img src="/chart.png" alt="A chart of the results"></button><figcaption>The results</figcaption></figure>` +
		`<button><img src="/screenshot.png" alt="A screenshot"></button><p aria-hidden="true">` + text +
		`After the screenshot.</p><p>` + text + `</p><div><button><img src="/icon-amp.svg" alt=""> Amp</button>` +
		`<button><img src="/icon-codex.svg"> Codex</button></div><p>` + text + `</p>` +
		`<figure><img src="/gallery-1.png" alt="The first picture"></figure><div><button>` +
		`<img src="/gallery-1.png" alt="The first picture"><span>Show the first picture</span></button></div><p>` + text + `</p>` +
		`<figure><button><img src="/diagram.png" alt="A diagram"></button><figcaption>The diagram</figcaption></figure>` +
		`<dialog id="lightbox"><figure><img src="/diagram.png" alt="A diagram"></figure></dialog><p>` + text +
		`</p><div class="lightbox" style="display: none"><img src="/photo.png" alt="A photo"></div><figure><button>` +
		`<img src="/photo.png" alt="A photo"></button><figcaption>The photo</figcaption></figure><p>` + text +
		`</p></article></body></html>`
	lr := UReadability{TimeOut: 30 * time.Second, SnippetSize: 200}
	_, rich := lr.getContent(context.Background(), page, "http://example.com/p", nil)
	assert.True(t, strings.HasPrefix(rich, readeckWrapper), "readeck's article")
	assert.Contains(t, rich, `src="http://example.com/chart.png"`, "a picture in a button")
	assert.Contains(t, rich, `src="http://example.com/screenshot.png"`, "a picture in a button outside a figure")
	assert.Contains(t, rich, "After the screenshot", "the element after a button is prepared too")
	assert.NotContains(t, rich, "icon-amp.svg", "a picture with an empty alt is decoration")
	assert.NotContains(t, rich, "icon-codex.svg", "a picture without alt is decoration")
	assert.Equal(t, 1, strings.Count(rich, "gallery-1.png"), "a thumbnail of a picture the page shows")
	assert.NotContains(t, rich, "Show the first picture", "the label of a thumbnail of a picture the page shows")
	assert.Equal(t, 1, strings.Count(rich, "diagram.png"), "a picture in a lightbox, which readeck keeps, counts as shown")
	assert.Contains(t, rich, `<img src="http://example.com/photo.png" alt="A photo"/><figcaption>The photo`,
		"a hidden element shows nothing")
	assert.NotContains(t, rich, "<button", "readeck's article has no buttons")
}

func TestGetContentShowsTabPanels(t *testing.T) {
	// a page shows one tab panel at a time; readeck skips the hidden ones
	text := strings.Repeat("Words of the article, with commas, many of them. ", 10)
	panel := func(n int, hiding, caption string) string {
		return fmt.Sprintf(`<div role="tabpanel" id="panel-%d" %s><figure><img src="/chart-%d.png" alt="Chart %d">%s</figure></div>`,
			n, hiding, n, n, caption)
	}
	lr := UReadability{TimeOut: 30 * time.Second, SnippetSize: 200}

	page := `<html><body><article><p>` + text + `</p><div class="media">` +
		panel(0, `aria-hidden="false"`, "<figcaption><div>The model resolves issues.</div></figcaption>") +
		panel(1, `aria-hidden="true"`, "<figcaption><div>The model reasons over long contexts.</div></figcaption>") +
		panel(2, `hidden`, "<figcaption><div>The model finds vulnerabilities.</div></figcaption>") +
		`</div><p>` + text + `</p><div class="quotes"><div role="tabpanel"><p>“The first quote from a customer.”</p></div>` +
		`<div role="tabpanel" aria-hidden="true"><figure><p>“The second quote from a customer.”</p></figure></div>` +
		`<div role="tabpanel" aria-hidden="true"><figure><img src="/portrait.jpg" alt="The customer" width="32" height="32">` +
		`<p>“The third quote from a customer.”</p></figure></div><div role="tabpanel" hidden><figure><blockquote>` +
		`<p>“The fourth quote from a customer.”</p></blockquote><figcaption><img src="/avatar.jpg" alt="The customer" ` +
		`class="h-10 w-10">The customer, at a company</figcaption></figure></div></div><p>` +
		text + `</p></article></body></html>`
	_, rich := lr.getContent(context.Background(), page, "http://example.com/p", nil)
	assert.True(t, strings.HasPrefix(rich, readeckWrapper), "readeck's article")
	for n := range 3 {
		assert.Contains(t, rich, fmt.Sprintf(`src="http://example.com/chart-%d.png"`, n), "a panel with a captioned chart")
	}
	assert.Contains(t, rich, "The first quote from a customer")
	assert.NotContains(t, rich, "The second quote from a customer", "a hidden panel without a picture stays hidden")
	assert.NotContains(t, rich, "The third quote from a customer", "a hidden panel with an icon-sized portrait stays hidden")
	assert.NotContains(t, rich, "The fourth quote from a customer", "a hidden panel with a portrait in its caption stays hidden")

	// two or more pictures without text make readeck delete what holds them, the shown chart with them, even on a
	// page where captioned charts come back
	page = `<html><body><article><p>` + text + `</p><div class="media">` + panel(0, `aria-hidden="false"`, "") +
		panel(1, `aria-hidden="true"`, "") + panel(2, `aria-hidden="true"`, "") + `</div><p>` + text +
		`</p><div class="media">` + panel(3, `aria-hidden="false"`, "<figcaption><div>The model resolves issues.</div></figcaption>") +
		panel(4, `aria-hidden="true"`, "<figcaption><div>The model reasons over long contexts.</div></figcaption>") +
		panel(5, `aria-hidden="true"`, "<figcaption><div>The model finds vulnerabilities.</div></figcaption>") +
		`</div><p>` + text + `</p></article></body></html>`
	_, rich = lr.getContent(context.Background(), page, "http://example.com/p", nil)
	assert.True(t, strings.HasPrefix(rich, readeckWrapper), "readeck's article")
	assert.Contains(t, rich, `src="http://example.com/chart-0.png"`, "the shown chart")
	assert.NotContains(t, rich, "chart-1.png", "a panel with a chart and no text stays hidden")
	assert.Contains(t, rich, `src="http://example.com/chart-5.png"`, "a panel with a captioned chart")

	// a caption that is not a paragraph leaves readeck with three pictures and no paragraph, and it deletes them all
	page = `<html><body><article><p>` + text + `</p><div class="media">` +
		panel(0, `aria-hidden="false"`, "<figcaption>The model resolves issues.</figcaption>") +
		panel(1, `aria-hidden="true"`, "<figcaption>The model reasons over long contexts.</figcaption>") +
		panel(2, `aria-hidden="true"`, "<figcaption>The model finds vulnerabilities.</figcaption>") +
		`</div><p>` + text + `</p></article></body></html>`
	_, rich = lr.getContent(context.Background(), page, "http://example.com/p", nil)
	assert.True(t, strings.HasPrefix(rich, readeckWrapper), "readeck's article")
	assert.Contains(t, rich, `src="http://example.com/chart-0.png"`, "the shown chart, when readeck would delete the panels")

	// the tabs are thumbnails of the charts in the panels, and each chart is in the article once
	page = `<html><body><article><p>` + text + `</p><div class="media"><div role="tablist">` +
		`<button role="tab"><img src="/chart-0.png" alt="Chart 0"></button><button role="tab"><img src="/chart-1.png" alt="Chart 1">` +
		`</button></div>` + panel(0, `aria-hidden="false"`, "<figcaption><div>The model resolves issues.</div></figcaption>") +
		panel(1, `aria-hidden="true"`, "<figcaption><div>The model reasons over long contexts.</div></figcaption>") +
		`</div><p>` + text + `</p></article></body></html>`
	_, rich = lr.getContent(context.Background(), page, "http://example.com/p", nil)
	assert.True(t, strings.HasPrefix(rich, readeckWrapper), "readeck's article")
	assert.Equal(t, 1, strings.Count(rich, "chart-1.png"), "a chart in a panel shown, and its tab")

	// thumbnails that are not tabs, beside the panels
	_, rich = lr.getContent(context.Background(), strings.ReplaceAll(page, `<button role="tab">`, `<button>`), "http://example.com/p", nil)
	assert.True(t, strings.HasPrefix(rich, readeckWrapper), "readeck's article")
	assert.Equal(t, 1, strings.Count(rich, "chart-1.png"), "a chart in a panel shown, and its thumbnail")

	// the charts in the panels are in zoom buttons too; the one kept is the chart beside its caption, not the tab
	page = strings.ReplaceAll(page, `<figure><img src="/chart-1.png" alt="Chart 1">`,
		`<figure><button><img src="/chart-1.png" alt="Chart 1"></button>`)
	_, rich = lr.getContent(context.Background(), page, "http://example.com/p", nil)
	assert.True(t, strings.HasPrefix(rich, readeckWrapper), "readeck's article")
	assert.Equal(t, 1, strings.Count(rich, "chart-1.png"), "a chart in a zoom button in a panel, and its tab")
	assert.Contains(t, rich, `alt="Chart 1"/><figcaption>`, "the chart beside its caption")
}

func TestGetContentKeepsButtonPicturesEdgeCases(t *testing.T) {
	text := strings.Repeat("Words of the article, with commas, many of them. ", 10)
	lr := UReadability{TimeOut: 30 * time.Second, SnippetSize: 200}
	page := `<html><head><template><img src="/template.png" alt="In a template"></template></head><body><article><p>` +
		text + `</p><figure><button hidden><img src="/alternate.png" alt="An alternate chart"></button></figure><p>` + text +
		`</p><figure><button><img data-src="/lazy.png" alt="A lazy picture"></button></figure><p>` + text +
		`</p><figure><button><img src="/template.png" alt="In a template"></button></figure><p>` + text + `</p></article></body></html>`
	_, rich := lr.getContent(context.Background(), page, "http://example.com/p", nil)
	assert.True(t, strings.HasPrefix(rich, readeckWrapper), "readeck's article")
	assert.NotContains(t, rich, "alternate.png", "a hidden button stays hidden")
	assert.Contains(t, rich, "http://example.com/lazy.png", "a picture loaded lazily")
	assert.Contains(t, rich, "http://example.com/template.png", "a template shows nothing")

	// a gallery shows one slide and hides the rest, with a strip of thumbnails beside them; the thumbnails of the
	// hidden slides with the shown slide make readeck delete the gallery, so the page is used without them
	gallery := `<html><body><article><p>` + text + `</p><div class="gallery">` +
		`<figure><img src="/slide-1.png" alt="Slide 1"></figure><figure hidden><img src="/slide-2.png" alt="Slide 2"></figure>` +
		`<figure hidden><img src="/slide-3.png" alt="Slide 3"></figure><button><img src="/slide-1.png" alt="Slide 1"></button>` +
		`<button><img src="/slide-2.png" alt="Slide 2"></button><button><img src="/slide-3.png" alt="Slide 3"></button></div><p>` +
		text + `</p></article></body></html>`
	_, rich = lr.getContent(context.Background(), gallery, "http://example.com/p", nil)
	assert.True(t, strings.HasPrefix(rich, readeckWrapper), "readeck's article")
	assert.Contains(t, rich, "http://example.com/slide-1.png", "the shown slide")

	// pictures readeck keeps do not make up for text it deletes with pictures it does not keep
	page = `<html><body><article><p>` + text + `</p><figure><button><img src="/chart.png" alt="A chart"></button></figure><p>` +
		text + `</p><div class="install"><div><button><img src="/amp.png" alt="Amp"></button><button><img src="/codex.png" alt="Codex">` +
		`</button><button><img src="/pi.png" alt="Pi"></button><button><img src="/kiro.png" alt="Kiro"></button>` +
		`<button><img src="/droid.png" alt="Droid"></button></div><div>Install it with one command</div></div><p>` + text +
		`</p></article></body></html>`
	_, rich = lr.getContent(context.Background(), page, "http://example.com/p", nil)
	assert.True(t, strings.HasPrefix(rich, readeckWrapper), "readeck's article")
	assert.Contains(t, rich, "Install it with one command", "text readeck deletes with the pictures")

	// captions it gets back elsewhere do not make up for that text
	withCaptions := strings.Replace(page, `</p></article>`, `</p><div class="media"><div role="tabpanel"><figure>`+
		`<img src="/chart-0.png" alt="Chart 0"><figcaption><div>The model resolves issues across many languages.</div>`+
		`</figcaption></figure></div><div role="tabpanel" hidden><figure><img src="/chart-1.png" alt="Chart 1"><figcaption>`+
		`<div>The model reasons over long contexts better than any model before it.</div></figcaption></figure></div>`+
		`</div><p>`+text+`</p></article>`, 1)
	_, rich = lr.getContent(context.Background(), withCaptions, "http://example.com/p", nil)
	assert.True(t, strings.HasPrefix(rich, readeckWrapper), "readeck's article")
	assert.Contains(t, rich, "Install it with one command", "text readeck deletes, with captions gained elsewhere")

	// text outside a paragraph
	inSection := strings.Replace(page, `<div>Install it with one command</div>`, `<section><span>Install it with one command</span></section>`, 1)
	_, rich = lr.getContent(context.Background(), inSection, "http://example.com/p", nil)
	assert.True(t, strings.HasPrefix(rich, readeckWrapper), "readeck's article")
	assert.Contains(t, rich, "Install it with one command", "text readeck deletes, outside a paragraph")

	// a longer word elsewhere does not stand for the words deleted
	longer := strings.Replace(page, `<p>`+text+`</p></article>`, `<p>`+text+`Install it with one commander.</p></article>`, 1)
	_, rich = lr.getContent(context.Background(), longer, "http://example.com/p", nil)
	assert.True(t, strings.HasPrefix(rich, readeckWrapper), "readeck's article")
	assert.Contains(t, rich, "<p>Install it with one command</p>", "text readeck deletes, with a longer word elsewhere")

	// the words of a run of inline text are found together, not in two paragraphs
	split := strings.Replace(page, `<div>Install it with one command</div>`, `<section><span>Do not</span> <code>reboot</code></section>`, 1)
	split = strings.Replace(split, `<p>`+text+`</p></article>`, `<p>`+text+`Do not disconnect the power. A reboot takes a minute.</p></article>`, 1)
	_, rich = lr.getContent(context.Background(), split, "http://example.com/p", nil)
	assert.True(t, strings.HasPrefix(rich, readeckWrapper), "readeck's article")
	assert.Contains(t, rich, "<code>reboot</code>", "a run of inline text readeck deletes, its words found apart")

	// pictures it gets back elsewhere do not make up for the slide readeck deletes with the gallery
	page = strings.Replace(gallery, "</article>", `<figure><button><img src="/zoom-a.png" alt="Zoom A"></button></figure><p>`+
		text+`</p><figure><button><img src="/zoom-b.png" alt="Zoom B"></button></figure><p>`+text+`</p></article>`, 1)
	_, rich = lr.getContent(context.Background(), page, "http://example.com/p", nil)
	assert.True(t, strings.HasPrefix(rich, readeckWrapper), "readeck's article")
	assert.Contains(t, rich, "http://example.com/slide-1.png", "the shown slide, with pictures gained elsewhere")

	// pictures that share a placeholder src are told apart by their srcset
	page = strings.Replace(gallery, `<figure><img src="/slide-1.png" alt="Slide 1"></figure>`,
		`<figure><img src="/blank.gif" srcset="/slide-1.png 1x" alt="Slide 1"></figure>`, 1)
	page = strings.Replace(page, "</article>", `<figure><img src="/blank.gif" srcset="/cover.png 1x" alt="Cover"></figure><p>`+
		text+`</p></article>`, 1)
	_, rich = lr.getContent(context.Background(), page, "http://example.com/p", nil)
	assert.True(t, strings.HasPrefix(rich, readeckWrapper), "readeck's article")
	assert.Contains(t, rich, "http://example.com/slide-1.png", "the shown slide, with a placeholder src")

	// the same, with the address on a source element
	page = strings.Replace(gallery, `<figure><img src="/slide-1.png" alt="Slide 1"></figure>`,
		`<figure><picture><source srcset="/slide-1.png"><img src="/blank.gif" alt="Slide 1"></picture></figure>`, 1)
	page = strings.Replace(page, "</article>", `<figure><img src="/blank.gif" srcset="/cover.png 1x" alt="Cover"></figure><p>`+
		text+`</p></article>`, 1)
	_, rich = lr.getContent(context.Background(), page, "http://example.com/p", nil)
	assert.True(t, strings.HasPrefix(rich, readeckWrapper), "readeck's article")
	assert.Contains(t, rich, "http://example.com/slide-1.png", "the shown slide, with its address on a source element")
}

func TestGetContentLeavesButtonIcons(t *testing.T) {
	text := strings.Repeat("Words of the article, with commas, many of them. ", 10)
	page := `<html><body><article><p>` + text + `</p><div class="code"><pre><code>go test ./...</code></pre>` +
		`<button class="copy"><img src="/assets/copy.svg?v=2" alt="Copy code"></button></div><p>` + text +
		`</p><figure><button><img src="/expand.png" alt="Expand" width="24" height="24"></button></figure><p>` + text +
		`</p><p>By the author <a href="https://www.linkedin.com/in/author"><button class="social">` +
		`<img src="/linkedin.png" alt="LinkedIn"></button></a></p><p>` + text + `</p>` +
		`<figure><button class="zoom"><img src="/chart.png" alt="A chart"><img src="/zoom-icon.png" alt="">` +
		`<svg viewBox="0 0 16 16"><path d="M0 0h16v16H0z"></path></svg><span class="icon"><svg viewBox="0 0 8 8">` +
		`<path d="M0 0h8v8H0z"></path></svg></span></button>` +
		`<figcaption>The chart</figcaption></figure><p>` + text + `</p>` +
		`<figure><button class="zoom"><img src="/photo.png" alt="A photo"></button><figcaption>The photo</figcaption></figure><p>` +
		text + `</p><div class="thumbs"><button><img src="/photo.png" alt="A photo"></button>` +
		`<button><img src="/photo-2.png" alt="Another photo"></button></div><p>` + text + `</p></article></body></html>`
	lr := UReadability{TimeOut: 30 * time.Second, SnippetSize: 200}
	_, rich := lr.getContent(context.Background(), page, "http://example.com/p", nil)
	assert.True(t, strings.HasPrefix(rich, readeckWrapper), "readeck's article")
	assert.NotContains(t, rich, "copy.svg", "an svg icon")
	assert.NotContains(t, rich, "expand.png", "a picture declared under 64 pixels")
	assert.NotContains(t, rich, "linkedin.png", "a button inside a link")
	assert.Contains(t, rich, "http://example.com/chart.png")
	assert.NotContains(t, rich, "zoom-icon.png", "an icon beside the picture in its button")
	assert.NotContains(t, rich, "<svg", "an svg icon beside the picture in its button")
	assert.Equal(t, 1, strings.Count(rich, "http://example.com/photo.png"), "a thumbnail of a picture got back from a button")

	// a comparison button holds a picture the page shows and one it does not
	page = `<html><body><article><p>` + text + `</p><figure><img src="/before.jpg" alt="Before"></figure><p>` + text +
		`</p><figure><button><img src="/before.jpg" alt="Before"><img src="/after.jpg" alt="After"></button></figure><p>` +
		text + `</p></article></body></html>`
	_, rich = lr.getContent(context.Background(), page, "http://example.com/p", nil)
	assert.True(t, strings.HasPrefix(rich, readeckWrapper), "readeck's article")
	assert.Contains(t, rich, "http://example.com/after.jpg")
	assert.Equal(t, 1, strings.Count(rich, "http://example.com/before.jpg"), "a picture the page shows, beside a new one in a button")
}

func TestGetContentKeepsFigureWithLinkedCaption(t *testing.T) {
	// the caption is a credit link in bold italics; readeck counts it as link text and deletes the figure with its picture
	text := strings.Repeat("Words of the article, with commas, many of them. ", 10)
	page := `<html><body><article><p>` + text + `</p><div class="captioned-image-container"><figure>` +
		`<a class="image-link" href="https://cdn.example.com/chart.png"><div class="image2-inset"><picture>` +
		`<img src="https://cdn.example.com/chart.png" alt=""></picture></div></a><figcaption class="image-caption"><em>` +
		`<span>Source: </span><strong><a href="https://example.org/study">The study of how developers use the tools</a></strong></em>` +
		`</figcaption></figure></div><p>` + text + `</p></article></body></html>`
	lr := UReadability{TimeOut: 30 * time.Second, SnippetSize: 200}
	_, rich := lr.getContent(context.Background(), page, "http://example.com/p", nil)
	assert.True(t, strings.HasPrefix(rich, readeckWrapper), "readeck's article")
	assert.Contains(t, rich, `src="https://cdn.example.com/chart.png"`, "the picture of a figure with a linked caption")
	assert.Contains(t, rich, `<a href="https://example.org/study">The study of how developers use the tools</a>`)

	// lifting a credit can make readeck delete a gallery the plain parse keeps half of; the plain parse wins then
	page = `<html><body><article><p>` + text + `</p><div><figure><img src="https://cdn.example.com/a.jpg" alt="A"></figure>` +
		`<div><figure><img src="https://cdn.example.com/b.jpg" alt="B"><figcaption><em><a href="/credit">Photo credit</a></em>` +
		`</figcaption></figure></div></div><p>` + text + `</p></article></body></html>`
	_, rich = lr.getContent(context.Background(), page, "http://example.com/p", nil)
	assert.True(t, strings.HasPrefix(rich, readeckWrapper), "readeck's article")
	assert.Contains(t, rich, "https://cdn.example.com/a.jpg", "a picture the plain parse keeps")

	// a hidden link in a caption stays hidden
	page = `<html><body><article><p>` + text + `</p><figure><img src="https://cdn.example.com/photo.png" alt="A photo">` +
		`<figcaption>The photo <span style="display:none"><a href="/buy">Buy a print</a></span></figcaption></figure><p>` +
		text + `</p></article></body></html>`
	_, rich = lr.getContent(context.Background(), page, "http://example.com/p", nil)
	assert.True(t, strings.HasPrefix(rich, readeckWrapper), "readeck's article")
	assert.Contains(t, rich, "https://cdn.example.com/photo.png")
	assert.NotContains(t, rich, "Buy a print", "a hidden link in a caption")

	// a share control in a caption is left to readeck, which removes it
	page = strings.Replace(page, `<span style="display:none"><a href="/buy">Buy a print</a></span>`,
		`<span class="share"><a href="/share">Share this photo</a></span>`, 1)
	_, rich = lr.getContent(context.Background(), page, "http://example.com/p", nil)
	assert.True(t, strings.HasPrefix(rich, readeckWrapper), "readeck's article")
	assert.NotContains(t, rich, "Share this photo", "a share control in a caption")
}

func TestGetContentClosedDialogs(t *testing.T) {
	// readeck keeps a dialog the page has not opened, such as a lightbox; its pictures count as shown, so the button
	// that opens it goes with readeck and each picture is in the article once
	text := strings.Repeat("Words of the article, with commas, many of them. ", 10)
	page := `<html><body><article><p>` + text + `</p><figure><button><img src="/lightbox.png" alt="A photo"></button>` +
		`</figure><dialog class="lightbox"><figure><img src="/lightbox.png" alt="A photo"><img src="/second.png" ` +
		`alt="Another photo"></figure></dialog><p>` + text + `</p></article></body></html>`
	lr := UReadability{TimeOut: 30 * time.Second, SnippetSize: 200}
	_, rich := lr.getContent(context.Background(), page, "http://example.com/p", nil)
	assert.True(t, strings.HasPrefix(rich, readeckWrapper), "readeck's article")
	assert.Equal(t, 1, strings.Count(rich, "http://example.com/lightbox.png"), "a picture of the lightbox, once")
	assert.Contains(t, rich, "http://example.com/second.png")
}
func TestGetContentLeavesResizedThumbnails(t *testing.T) {
	text := strings.Repeat("Words of the article, with commas, many of them. ", 10)
	lr := UReadability{TimeOut: 30 * time.Second, SnippetSize: 200}
	for name, srcs := range map[string][2]string{
		"size suffix":  {"/photo-1-1200x800.jpg", "/photo-1-150x150.jpg"},
		"thumb suffix": {"/photo-1.jpg", "/photo-1_thumb.jpg"},
		"size query":   {"/photo-1.jpg?w=1200&q=80", "/photo-1.jpg?w=150&q=80"},
		"image proxy":  {"/_next/image?url=%2Fphoto-1.jpg&w=1920", "/_next/image?url=%2Fphoto-1.jpg&w=256"},
		"cdn proxy": {"/cdn-cgi/image/width=1920,quality=75/https://img.example.com/photo-1.jpg",
			"/cdn-cgi/image/width=256,quality=75/https://img.example.com/photo-1.jpg"},
	} {
		t.Run(name, func(t *testing.T) {
			page := `<html><body><article><p>` + text + `</p><figure><img src="` + srcs[0] + `" alt="The photo">` +
				`</figure><p>` + text + `</p><ul class="thumbs"><li><button><img src="` + srcs[1] + `" alt="The photo">` +
				`</button></li><li><button><img src="/other.jpg" alt="Another photo"></button></li></ul><p>` + text +
				`</p></article></body></html>`
			_, rich := lr.getContent(context.Background(), page, "http://example.com/p", nil)
			assert.True(t, strings.HasPrefix(rich, readeckWrapper), "readeck's article")
			assert.NotContains(t, rich, strings.ReplaceAll(srcs[1], "&", "&amp;"), "a thumbnail of the photo the page shows")
		})
	}

	// two photos behind one image proxy are two photos
	page := `<html><body><article><p>` + text + `</p><figure><img src="/_next/image?url=%2Fphoto-1.jpg&w=1920" alt="One">` +
		`</figure><p>` + text + `</p><figure><button><img src="/_next/image?url=%2Fphoto-2.jpg&w=1920" alt="Two"></button>` +
		`</figure><p>` + text + `</p></article></body></html>`
	_, rich := lr.getContent(context.Background(), page, "http://example.com/p", nil)
	assert.True(t, strings.HasPrefix(rich, readeckWrapper), "readeck's article")
	assert.Contains(t, rich, "photo-2.jpg", "a photo behind the proxy that shows another")

	page = strings.ReplaceAll(page, "/_next/image?url=%2F", "/cdn-cgi/image/width=1920,quality=75/https://img.example.com/")
	page = strings.ReplaceAll(page, ".jpg&w=1920", ".jpg")
	_, rich = lr.getContent(context.Background(), page, "http://example.com/p", nil)
	assert.True(t, strings.HasPrefix(rich, readeckWrapper), "readeck's article")
	assert.Contains(t, rich, "img.example.com/photo-2.jpg", "a photo behind the cdn proxy that shows another")

	// two photos told apart by their query are two photos
	page = `<html><body><article><p>` + text + `</p><figure><img src="/image.php?id=7&image=first" alt="One"></figure><p>` +
		text + `</p><figure><button><img src="/image.php?id=7&image=second&w=1200" alt="Two"></button></figure><p>` + text +
		`</p></article></body></html>`
	_, rich = lr.getContent(context.Background(), page, "http://example.com/p", nil)
	assert.True(t, strings.HasPrefix(rich, readeckWrapper), "readeck's article")
	assert.Contains(t, rich, "image=second", "a photo whose query names another picture")
}

func TestKeepsPictures(t *testing.T) {
	assert.True(t, keepsPictures(`<img src="a.jpg"><img src="b.jpg">`, `<img src="a.jpg">`))
	assert.False(t, keepsPictures(`<img src="a.jpg?w=300">`, `<img src="a.jpg?w=1200">`), "another size of the picture is another file")
	assert.False(t, keepsPictures(`<img src="image.php?image=b">`, `<img src="image.php?image=a">`))
}

func TestGetContentShowsHiddenArticleBehindPictures(t *testing.T) {
	// the article is hidden until a script runs, and the page shows a teaser and a picture in a button; what the
	// button holds does not make the teaser long enough to pass for the article
	teaser := strings.Repeat("A short teaser of the post. ", 8)
	text := strings.Repeat("Words of the hidden article, with commas, many of them. ", 20)
	page := `<html><body><div class="teaser"><p>` + teaser + `</p><figure><button><img src="/lead.png" alt="The lead picture">` +
		`<span>The lead picture of the post, taken on the day</span></button></figure></div><div hidden><article><p>` + text +
		`</p></article></div></body></html>`
	lr := UReadability{TimeOut: 30 * time.Second, SnippetSize: 200}
	content, _ := lr.getContent(context.Background(), page, "http://example.com/p", nil)
	assert.Contains(t, content, "Words of the hidden article", "the hidden article")
}

func TestGetContentMediaPageWithPictureButton(t *testing.T) {
	// a photo page without text: a label in a picture button must not stand in for an article, or readeck's cleaning
	// takes the pictures that mediaOnly keeps
	page := `<html><body><article><div class="photoset"><figure><img src="/a.jpg" alt="A"></figure><figure>` +
		`<img src="/b.jpg" alt="B"></figure></div><figure><button class="zoom"><img src="/d.jpg" alt="The harbour at dawn">` +
		`<span class="sr-only">View full size</span></button></figure></article></body></html>`
	lr := UReadability{TimeOut: 30 * time.Second, SnippetSize: 200}
	content, rich := lr.getContent(context.Background(), page, "http://example.com/p", nil)
	assert.Empty(t, content)
	assert.Contains(t, rich, "/a.jpg")
	assert.Contains(t, rich, "/b.jpg")
}

func TestExtractHTML(t *testing.T) {
	page, err := os.ReadFile("testdata/poiezdka-s-apple-maps.html")
	require.NoError(t, err)
	var fetches int
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/2015/09/25/poiezdka-s-apple-maps/" {
			fetches++
			_, _ = w.Write(page)
			return
		}
		http.NotFound(w, r)
	}))
	defer ts.Close()
	pageURL := ts.URL + "/2015/09/25/poiezdka-s-apple-maps/"

	t.Run("same article as the fetched page, without a fetch", func(t *testing.T) {
		lr := UReadability{TimeOut: 30 * time.Second, SnippetSize: 200}
		fetched, err := lr.Extract(context.Background(), pageURL)
		require.NoError(t, err)
		fetches = 0

		res, err := lr.ExtractHTML(context.Background(), pageURL, string(page))
		require.NoError(t, err)
		assert.Zero(t, fetches, "the page itself is not fetched")
		assert.NotEmpty(t, res.Content)
		assert.Equal(t, fetched.Content, res.Content)
		assert.Equal(t, fetched.Rich, res.Rich)
		assert.Equal(t, fetched.Title, res.Title)
		assert.Equal(t, pageURL, res.URL)
		assert.Equal(t, "text/html", res.ContentType)
		assert.Equal(t, "utf-8", res.Charset)
	})

	t.Run("the rule for the url applies", func(t *testing.T) {
		rule := datastore.Rule{Content: ".content p:first-of-type", Enabled: true}
		rules := &mocks.RulesMock{GetFunc: func(_ context.Context, rURL string) (datastore.Rule, bool) {
			return rule, rURL == pageURL
		}}
		lr := UReadability{TimeOut: 30 * time.Second, SnippetSize: 200, Rules: rules}
		byRule, err := lr.ExtractByRule(context.Background(), pageURL, &rule)
		require.NoError(t, err)
		plain := UReadability{TimeOut: 30 * time.Second, SnippetSize: 200}
		general, err := plain.ExtractHTML(context.Background(), pageURL, string(page))
		require.NoError(t, err)
		require.NotEqual(t, general.Rich, byRule.Rich, "the rule must select something else than the general parser")

		res, err := lr.ExtractHTML(context.Background(), pageURL, string(page))
		require.NoError(t, err)
		require.Len(t, rules.GetCalls(), 1)
		assert.Equal(t, pageURL, rules.GetCalls()[0].RURL)
		assert.Equal(t, byRule.Rich, res.Rich)
	})

	t.Run("a reddit post page becomes the post with its comments", func(t *testing.T) {
		post, err := os.ReadFile("testdata/sites/reddit/post.html")
		require.NoError(t, err)
		lr := UReadability{TimeOut: 30 * time.Second, SnippetSize: 200}
		postURL := "https://www.reddit.com/r/testsub/comments/abc123/testing_the_converter/"
		res, err := lr.ExtractHTML(context.Background(), postURL, string(post))
		require.NoError(t, err)
		assert.Equal(t, postURL, res.URL)
		assert.Equal(t, "Testing the converter with a long title", res.Title)
		assert.Contains(t, res.Content, "Top comment from alice.")
		assert.NotContains(t, res.Content, "cookies")
		assert.Equal(t, "site:reddit", res.Parser)
	})

	t.Run("a hacker news thread becomes the story with its comments", func(t *testing.T) {
		thread, err := os.ReadFile("testdata/sites/hackernews/item.html")
		require.NoError(t, err)
		lr := UReadability{TimeOut: 30 * time.Second, SnippetSize: 200}
		res, err := lr.ExtractHTML(context.Background(), "https://news.ycombinator.com/item?id=100", string(thread))
		require.NoError(t, err)
		assert.Equal(t, "site:hackernews", res.Parser)
		assert.Equal(t, "Testing the converter with a story", res.Title)
		assert.Contains(t, res.Content, "Reply from carol to bob.")
		assert.NotContains(t, res.Rich, "<table")
	})

	t.Run("not a page url", func(t *testing.T) {
		lr := UReadability{TimeOut: 30 * time.Second, SnippetSize: 200}
		for _, u := range []string{"", "/relative/path", "file:///etc/passwd", "javascript:alert(1)", "https://", "http://[::1", "https://:443/article"} {
			res, err := lr.ExtractHTML(context.Background(), u, string(page))
			require.ErrorIs(t, err, ErrNotPageURL, u)
			assert.Nil(t, res)
		}
	})
}
