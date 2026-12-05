package extractor

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ukeeper/ukeeper-readability/datastore"
	"github.com/ukeeper/ukeeper-readability/extractor/mocks"
)

func TestArchiveRetriever(t *testing.T) {
	const page = "<html><head><title>Archived</title></head><body><p>archived text</p></body></html>"
	gz := func(s string) []byte {
		var b bytes.Buffer
		zw := gzip.NewWriter(&b)
		_, _ = zw.Write([]byte(s))
		_ = zw.Close()
		return b.Bytes()
	}
	const pageURL = "https://example.com/detail.cfm?id=42"

	tests := []struct {
		name      string
		index     func(w http.ResponseWriter)
		copy      func(w http.ResponseWriter)
		wantBody  string
		wantErr   string
		noArchive bool
		binary    bool
		later     bool // the Wayback Machine is unavailable for now, so asking again may succeed
	}{
		{name: "newest copy",
			index: func(w http.ResponseWriter) { _, _ = w.Write([]byte("20251207180745\n")) },
			copy: func(w http.ResponseWriter) {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				_, _ = w.Write([]byte(page))
			},
			wantBody: page},
		{name: "a PDF copy is refused",
			index: func(w http.ResponseWriter) { _, _ = w.Write([]byte("20251207180745\n")) },
			copy: func(w http.ResponseWriter) {
				w.Header().Set("Content-Type", "application/pdf")
				_, _ = w.Write([]byte("%PDF-1.7"))
			},
			wantErr: "binary content: application/pdf", binary: true},
		{name: "a PDF copy cut short is refused as binary, before reading",
			index: func(w http.ResponseWriter) { _, _ = w.Write([]byte("20251207180745\n")) },
			copy: func(w http.ResponseWriter) {
				w.Header().Set("Content-Type", "application/pdf")
				w.Header().Set("Content-Length", "1000000")
				_, _ = w.Write([]byte("%PDF-1.7"))
			},
			wantErr: "binary content: application/pdf", binary: true},
		{name: "copy encoded with gzip",
			index: func(w http.ResponseWriter) { _, _ = w.Write([]byte("20251207180745\n")) },
			copy: func(w http.ResponseWriter) {
				w.Header().Set("Content-Encoding", "gzip")
				_, _ = w.Write(gz(page))
			},
			wantBody: page},
		{name: "stored gzip bytes without the header",
			index:    func(w http.ResponseWriter) { _, _ = w.Write([]byte("20251207180745\n")) },
			copy:     func(w http.ResponseWriter) { _, _ = w.Write(gz(page)) },
			wantBody: page},
		{name: "no copy",
			index:     func(w http.ResponseWriter) { _, _ = w.Write([]byte("\n")) },
			wantErr:   "wayback machine: no archived copy of " + pageURL,
			noArchive: true},
		{name: "index unavailable",
			index:   func(w http.ResponseWriter) { w.WriteHeader(http.StatusServiceUnavailable) },
			wantErr: "wayback machine: index for " + pageURL + ": unavailable for now: status 503", later: true},
		{name: "index rate limited",
			index:   func(w http.ResponseWriter) { w.WriteHeader(http.StatusTooManyRequests) },
			wantErr: "wayback machine: index for " + pageURL + ": unavailable for now: status 429", later: true},
		{name: "copy rate limited",
			index:   func(w http.ResponseWriter) { _, _ = w.Write([]byte("20251207180745\n")) },
			copy:    func(w http.ResponseWriter) { w.WriteHeader(http.StatusTooManyRequests) },
			wantErr: "wayback machine: copy 20251207180745 of " + pageURL + ": unavailable for now: status 429", later: true},
		{name: "index answers something else",
			index:   func(w http.ResponseWriter) { _, _ = w.Write([]byte("<html>maintenance</html>")) },
			wantErr: "unexpected answer"},
		{name: "corrupt copy encoded with gzip",
			index: func(w http.ResponseWriter) { _, _ = w.Write([]byte("20251207180745\n")) },
			copy: func(w http.ResponseWriter) {
				b := gz(page)
				b[len(b)-8] ^= 0xff // breaks the checksum
				w.Header().Set("Content-Encoding", "gzip")
				_, _ = w.Write(b)
			},
			wantErr: "corrupt copy: gzip: invalid checksum"},
		{name: "copy gone",
			index:   func(w http.ResponseWriter) { _, _ = w.Write([]byte("20251207180745\n")) },
			copy:    func(w http.ResponseWriter) { w.WriteHeader(http.StatusNotFound) },
			wantErr: "wayback machine: copy 20251207180745 of " + pageURL + ": status 404"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var copyPath string
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/cdx/search/cdx":
					assert.Equal(t, pageURL, r.URL.Query().Get("url"))
					assert.Equal(t, "statuscode:200", r.URL.Query().Get("filter"))
					tt.index(w)
				case tt.copy != nil:
					copyPath = r.URL.RequestURI()
					tt.copy(w)
				default:
					t.Errorf("unexpected request %s", r.URL)
				}
			}))
			defer ts.Close()

			res, err := (&ArchiveRetriever{BaseURL: ts.URL, Timeout: 5 * time.Second}).Retrieve(context.Background(), pageURL)
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				assert.Equal(t, tt.noArchive, errors.Is(err, ErrNoArchivedCopy))
				assert.Equal(t, tt.binary, errors.Is(err, ErrBinaryContent))
				assert.Equal(t, tt.later, errors.Is(err, ErrArchiveUnavailable))
				assert.ErrorIs(t, err, ErrArchive, "every archive failure is marked as one")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantBody, string(res.Body), "the copy as archived")
			assert.Equal(t, ts.URL+"/web/20251207180745im_/", res.MediaPrefix, "pictures are under the copy's timestamp")
			assert.Equal(t, pageURL, res.URL, "the article keeps the page's own address")
			assert.Equal(t, "/web/20251207180745id_/"+pageURL, copyPath, "the raw copy, without the archive's toolbar")
		})
	}
}

func TestArchiveRetrieverNoAnswer(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	base := ts.URL
	ts.Close() // nothing listens there any more

	_, err := (&ArchiveRetriever{BaseURL: base, Timeout: 5 * time.Second}).Retrieve(context.Background(), "https://example.com/a")
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrArchive)
	assert.ErrorIs(t, err, ErrArchiveUnavailable, "no answer at all may pass")
}

func TestArchiveRetrieverAnswerStopsPartWay(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/cdx/search/cdx" {
			_, _ = w.Write([]byte("20251207180745\n"))
			return
		}
		w.Header().Set("Content-Length", "100000")
		_, _ = w.Write([]byte("<html><body><p>the start"))
		w.(http.Flusher).Flush()
		<-r.Context().Done() // stalls until the client gives up
	}))
	defer ts.Close()

	_, err := (&ArchiveRetriever{BaseURL: ts.URL, Timeout: 300 * time.Millisecond}).Retrieve(context.Background(), "https://example.com/a")
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrArchiveUnavailable, "a copy cut short by the timeout may come whole later")
}

func TestArchiveRetrieverRedirectLoop(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/cdx/search/cdx" {
			_, _ = w.Write([]byte("20251207180745\n"))
			return
		}
		http.Redirect(w, r, r.URL.Path, http.StatusFound)
	}))
	defer ts.Close()

	_, err := (&ArchiveRetriever{BaseURL: ts.URL, Timeout: 5 * time.Second}).Retrieve(context.Background(), "https://example.com/a")
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrArchive)
	assert.NotErrorIs(t, err, ErrArchiveUnavailable, "a redirect loop stays a loop when asked again")
}

func TestArchiveRule(t *testing.T) {
	page := func(tag string) func(context.Context, string) (*RetrieveResult, error) {
		return func(_ context.Context, reqURL string) (*RetrieveResult, error) {
			h := make(http.Header)
			h.Set("Content-Type", "text/html; charset=utf-8")
			return &RetrieveResult{Body: []byte("<html><head><title>" + tag + "</title></head><body><p>body-" + tag + "</p></body></html>"),
				URL: reqURL, Header: h}, nil
		}
	}
	tests := []struct {
		name       string
		useArchive bool
		routeAll   bool
		wantTitle  string
	}{
		{name: "rule asks for the archive", useArchive: true, wantTitle: "archive"},
		{name: "archive wins over route-all", useArchive: true, routeAll: true, wantTitle: "archive"},
		{name: "other rules fetch the page", wantTitle: "http"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			httpR, cfR, archiveR := &RetrieverMock{RetrieveFunc: page("http")}, &RetrieverMock{RetrieveFunc: page("cf")}, &RetrieverMock{RetrieveFunc: page("archive")}
			lr := UReadability{TimeOut: time.Second, SnippetSize: 200, Retriever: httpR, CFRetriever: cfR, CFRouteAll: tt.routeAll, Archive: archiveR,
				Rules: &mocks.RulesMock{GetFunc: func(context.Context, string) (datastore.Rule, bool) {
					return datastore.Rule{Domain: "example.com", UseArchive: tt.useArchive}, true
				}}}
			if !tt.routeAll {
				lr.CFRetriever = nil
			}
			res, err := lr.Extract(context.Background(), "https://example.com/page")
			require.NoError(t, err)
			assert.Equal(t, tt.wantTitle, res.Title)
		})
	}
}

func TestPrefixMedia(t *testing.T) {
	const prefix = "https://web.archive.org/web/20251207180745im_/"
	base, err := url.Parse("https://example.com/detail.cfm?id=42")
	require.NoError(t, err)
	rich := `<div id="readability-page-1" class="page"><p>Café &amp; tea&nbsp;— <a href="https://example.com/other">link</a></p>` +
		`<img src="https://example.com/figs/one.png" srcset="/w=1,q=2/a.jpg 640w, https://cdn.example.org/one-3x.png 3x">` +
		`<img src="data:image/gif;base64,R0lGOD" srcset="data:image/gif;base64,R0lGODlhAQABAAAAACw=">` +
		`<picture><source srcset="two.webp" type="image/webp"><img data-src="` + prefix + `https://cdn.example.org/two.png"></picture>` +
		`<video poster="poster.jpg"><source src="clip.mp4"></video></div>`

	out := prefixMedia(rich, base, prefix)
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(out))
	require.NoError(t, err)

	assert.True(t, strings.HasPrefix(out, `<div id="readability-page-1" class="page">`), "the article keeps its wrapper: %s", out)
	assert.Equal(t, "https://example.com/other", doc.Find("a").AttrOr("href", ""), "links stay as they are")
	assert.Contains(t, doc.Find("p").Text(), "Café & tea —", "text is kept")
	assert.Equal(t, prefix+"https://example.com/figs/one.png", doc.Find("img").First().AttrOr("src", ""))
	assert.Equal(t, prefix+"https://example.com/w=1,q=2/a.jpg 640w, "+prefix+"https://cdn.example.org/one-3x.png 3x",
		doc.Find("img").First().AttrOr("srcset", ""), "an address with commas stays one candidate")
	assert.Equal(t, "data:image/gif;base64,R0lGOD", doc.Find("img").Eq(1).AttrOr("src", ""), "inline pictures stay")
	assert.Equal(t, "data:image/gif;base64,R0lGODlhAQABAAAAACw=", doc.Find("img").Eq(1).AttrOr("srcset", ""), "an inline srcset placeholder stays")
	assert.Equal(t, prefix+"https://example.com/two.webp", doc.Find("picture source").AttrOr("srcset", ""))
	assert.Equal(t, prefix+"https://cdn.example.org/two.png", doc.Find("picture img").AttrOr("data-src", ""), "an archived address is not prefixed twice")
	assert.Equal(t, prefix+"https://example.com/poster.jpg", doc.Find("video").AttrOr("poster", ""))
	assert.Equal(t, prefix+"https://example.com/clip.mp4", doc.Find("video source").AttrOr("src", ""))

	plain := "<p>no pictures</p>"
	assert.Equal(t, plain, prefixMedia(plain, base, prefix), "an article without media is returned as it is")
}

func TestArchiveRulePrefixesPictures(t *testing.T) {
	pic := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(bytes.Repeat([]byte{0x89}, 2048))
	}))
	defer pic.Close()
	const prefix = "https://web.archive.org/web/20251207180745im_/"
	archive := &RetrieverMock{RetrieveFunc: func(_ context.Context, reqURL string) (*RetrieveResult, error) {
		h := make(http.Header)
		h.Set("Content-Type", "text/html; charset=utf-8")
		body := `<html><head><title>Archived</title><meta property="og:image" content="/og.png"></head><body><article>` +
			`<p>` + strings.Repeat("Archived article text that is long enough for readeck. ", 20) + `</p>` +
			`<img src="` + pic.URL + `/fig.png" alt="figure"></article></body></html>`
		return &RetrieveResult{Body: []byte(body), URL: reqURL, Header: h, MediaPrefix: prefix}, nil
	}}
	lr := UReadability{TimeOut: 5 * time.Second, SnippetSize: 200, Archive: archive, Retriever: &RetrieverMock{},
		Rules: &mocks.RulesMock{GetFunc: func(context.Context, string) (datastore.Rule, bool) {
			return datastore.Rule{Domain: "example.com", UseArchive: true, Enabled: true}, true
		}}}

	res, err := lr.Extract(context.Background(), "https://example.com/page")
	require.NoError(t, err)
	assert.Contains(t, res.Rich, `src="`+prefix+pic.URL+`/fig.png"`, "the picture comes from the archive")
	assert.Equal(t, prefix+pic.URL+"/fig.png", res.Image)
	assert.Equal(t, []string{prefix + pic.URL + "/fig.png"}, res.AllImages)
	assert.Equal(t, prefix+"https://example.com/og.png", res.PageImage, "the page's own picture comes from the archive too")
	assert.Equal(t, "https://example.com/page", res.URL, "the article keeps the page's own address")
}

func TestWithoutTracking(t *testing.T) {
	tests := []struct{ in, want string }{
		{"https://queue.acm.org/detail.cfm?ref=rss&id=3674499", "https://queue.acm.org/detail.cfm?id=3674499"},
		{"https://medium.com/@a/post-1?source=rss----1&sk=abc", "https://medium.com/@a/post-1?sk=abc"},
		{"https://medium.com/@a/post-1?source=rss----1", "https://medium.com/@a/post-1"},
		{"https://example.com/caf\u00e9?ref=rss&id=42#part", "https://example.com/caf\u00e9?id=42#part"},
		{"https://example.com/caf\u00e9?id=42", "https://example.com/caf\u00e9?id=42"},
		{"https://example.com/article#section?utm_source=rss", "https://example.com/article#section?utm_source=rss"},
		{"https://example.com/p?id=1&utm_source=x&UTM_Medium=y&page=2", "https://example.com/p?id=1&page=2"},
		{"https://example.com/p?id=1", "https://example.com/p?id=1"},
		{"https://example.com/p", "https://example.com/p"},
		{"https://example.com/p?reference=1", "https://example.com/p?reference=1"},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, withoutTracking(tt.in), tt.in)
	}
}

func TestArchiveRetrieverWithoutTracking(t *testing.T) {
	const tracked = "https://example.com/detail.cfm?ref=rss&id=42"
	const bare = "https://example.com/detail.cfm?id=42"
	var copyPath string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/cdx/search/cdx" {
			if r.URL.Query().Get("url") == bare {
				_, _ = w.Write([]byte("20251207180745\n"))
			}
			return
		}
		copyPath = r.URL.RequestURI()
		_, _ = w.Write([]byte("<html><body><p>archived</p></body></html>"))
	}))
	defer ts.Close()
	a := &ArchiveRetriever{BaseURL: ts.URL, Timeout: 5 * time.Second}

	res, err := a.Retrieve(context.Background(), tracked)
	require.NoError(t, err)
	assert.Equal(t, "/web/20251207180745id_/"+bare, copyPath, "the copy of the address without tracking parameters")
	assert.Equal(t, tracked, res.URL)

	_, err = a.Retrieve(context.Background(), "https://example.com/other?ref=rss")
	require.ErrorIs(t, err, ErrNoArchivedCopy)
	assert.Contains(t, err.Error(), "no archived copy of https://example.com/other?ref=rss", "the error names the requested address")
}
