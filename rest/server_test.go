package rest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-pkgz/lgr"
	"github.com/go-pkgz/rest"
	"github.com/sashabaranov/go-openai"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/ukeeper/ukeeper-readability/datastore"
	"github.com/ukeeper/ukeeper-readability/extractor"
	"github.com/ukeeper/ukeeper-readability/extractor/mocks"
)

const letterBytes = "abcdefghijklmnopqrstuvwxyz"

func TestServer_FileServer(t *testing.T) {
	testHTMLName := "test-ureadability.html"
	dir := os.TempDir()
	testHTMLFile := filepath.Join(dir, testHTMLName)
	err := os.WriteFile(testHTMLFile, []byte("some html"), 0o600)
	require.NoError(t, err)

	srv := Server{
		Readability: extractor.UReadability{TimeOut: 30 * time.Second, SnippetSize: 300},
		Credentials: map[string]string{"admin": "password"},
	}
	ts := httptest.NewServer(srv.routes(dir))
	defer ts.Close()

	// no file served because it's outside of static dir
	body, code := get(t, ts.URL+"/"+testHTMLName)
	assert.Equal(t, http.StatusNotFound, code)
	assert.Contains(t, body, "404 page not found")
	ts.Close()

	_ = os.Mkdir(filepath.Join(dir, "static"), 0o700)
	require.NoError(t, os.Rename(testHTMLFile, filepath.Join(dir, "static", testHTMLName)))

	ts = httptest.NewServer(srv.routes(dir))
	body, code = get(t, ts.URL+"/"+testHTMLName)
	assert.Equal(t, http.StatusOK, code)
	assert.Equal(t, "some html", body)
	require.NoError(t, os.Remove(filepath.Join(dir, "static", testHTMLName)))
	require.NoError(t, os.Remove(filepath.Join(dir, "static")))
}

func TestServer_Shutdown(t *testing.T) {
	srv := Server{}
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)

	st := time.Now()
	require.NoError(t, srv.Run(ctx, "127.0.0.1", 0, "../web"))
	assert.Less(t, time.Since(st), time.Second, "should take about 200ms")
}

func TestServer_RunListenError(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port

	srv := Server{}
	err = srv.Run(context.Background(), "127.0.0.1", port, "../web")
	require.Error(t, err, "a port in use stops Run with an error")
	assert.Contains(t, err.Error(), "address already in use")
}

func TestServer_ShutdownWaitsForInFlightRequest(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	port := ln.Addr().(*net.TCPAddr).Port
	require.NoError(t, ln.Close())

	retriever := &slowRetriever{started: make(chan struct{}), release: make(chan struct{})}
	srv := Server{Readability: extractor.UReadability{TimeOut: 30 * time.Second, SnippetSize: 300,
		Rules: newRulesStoreMock(), Retriever: retriever}}
	ctx, cancel := context.WithCancel(context.Background())
	runErr := make(chan error, 1)
	go func() { runErr <- srv.Run(ctx, "127.0.0.1", port, "../web") }()

	baseURL := fmt.Sprintf("http://127.0.0.1:%d", port)
	require.Eventually(t, func() bool {
		resp, pingErr := http.Get(baseURL + "/ping")
		if pingErr != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}, 5*time.Second, 10*time.Millisecond, "server is up")

	type result struct {
		code int
		err  error
	}
	resCh := make(chan result, 1)
	go func() {
		resp, getErr := http.Get(baseURL + "/api/content/v1/parser?url=" + url.QueryEscape("http://example.com/article"))
		if getErr != nil {
			resCh <- result{err: getErr}
			return
		}
		_ = resp.Body.Close()
		resCh <- result{code: resp.StatusCode}
	}()

	select {
	case <-retriever.started: // the request is in the handler
	case res := <-resCh:
		t.Fatalf("request finished before reaching the retriever: code=%d, err=%v", res.code, res.err)
	case <-time.After(5 * time.Second):
		t.Fatal("request didn't reach the retriever")
	}
	cancel()
	select {
	case err = <-runErr:
		t.Fatalf("Run returned while a request was in flight, err=%v", err)
	case <-time.After(200 * time.Millisecond):
	}
	close(retriever.release)

	res := <-resCh
	require.NoError(t, res.err, "the in-flight request gets its answer")
	assert.Equal(t, http.StatusOK, res.code)
	require.NoError(t, <-runErr)
}

// slowRetriever signals started when Retrieve is called and answers only after release is closed
type slowRetriever struct {
	started chan struct{}
	release chan struct{}
}

func (r *slowRetriever) Retrieve(_ context.Context, reqURL string) (*extractor.RetrieveResult, error) {
	close(r.started)
	<-r.release
	body := "<html><head><title>Slow</title></head><body><article><p>" + strings.Repeat("Some article text. ", 50) +
		"</p></article></body></html>"
	return &extractor.RetrieveResult{Body: []byte(body), URL: reqURL, Header: http.Header{"Content-Type": {"text/html"}}}, nil
}

func TestServer_WrongAuth(t *testing.T) {
	ts, _ := startupT(t)
	defer ts.Close()

	// no credentials
	client := &http.Client{Timeout: 5 * time.Second}
	req, err := http.NewRequest("POST", ts.URL+"/api/rule", strings.NewReader("{}"))
	require.NoError(t, err)
	r, err := client.Do(req)
	require.NoError(t, err)
	require.NoError(t, r.Body.Close())
	assert.Equal(t, http.StatusUnauthorized, r.StatusCode)

	// wrong user
	req.SetBasicAuth("wrong_user", "password")
	r, err = client.Do(req)
	require.NoError(t, err)
	require.NoError(t, r.Body.Close())
	assert.Equal(t, http.StatusUnauthorized, r.StatusCode)

	// wrong password
	req.SetBasicAuth("admin", "wrong_password")
	r, err = client.Do(req)
	require.NoError(t, err)
	require.NoError(t, r.Body.Close())
	assert.Equal(t, http.StatusUnauthorized, r.StatusCode)
}

func TestServer_Extract(t *testing.T) {
	ts, _ := startupT(t)
	defer ts.Close()

	tss := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.String() == "/2015/11/26/vsiem-mirom-dlia-obshchiei-polzy/" {
			fh, err := os.Open("../extractor/testdata/vsiem-mirom-dlia-obshchiei-polzy.html")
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
	defer tss.Close()

	// happy path
	resp, err := post(t, ts.URL+"/api/extract",
		fmt.Sprintf(`{"url": "%s/2015/11/26/vsiem-mirom-dlia-obshchiei-polzy/"}`, tss.URL))
	require.NoError(t, err)
	b, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(b))
	require.NoError(t, resp.Body.Close())
	response := extractor.Response{}
	err = json.Unmarshal(b, &response)
	require.NoError(t, err)

	// legacy endpoint, same response is expected
	legacyBody, code := get(t, ts.URL+"/api/content/v1/parser"+
		fmt.Sprintf(`?url=%s/2015/11/26/vsiem-mirom-dlia-obshchiei-polzy/`, tss.URL))
	require.Equal(t, http.StatusOK, code)
	legacyResponse := extractor.Response{}
	err = json.Unmarshal([]byte(legacyBody), &legacyResponse)
	require.NoError(t, err)
	assert.Equal(t, response.Content, legacyResponse.Content)

	// wrong body
	resp, err = post(t, ts.URL+"/api/extract", "wrong_body")
	require.NoError(t, err)
	b, err = io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusInternalServerError, resp.StatusCode, string(b))
	require.NoError(t, resp.Body.Close())

	// no URL
	resp, err = post(t, ts.URL+"/api/extract", "{}")
	require.NoError(t, err)
	b, err = io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusBadRequest, resp.StatusCode, string(b))
	require.NoError(t, resp.Body.Close())

	// bad URL
	resp, err = post(t, ts.URL+"/api/extract", `{"url": "http://bad_url"}`)
	require.NoError(t, err)
	b, err = io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusBadRequest, resp.StatusCode, string(b))
	require.NoError(t, resp.Body.Close())
}

func TestServer_LegacyExtract(t *testing.T) {
	ts, srv := startupT(t)
	defer ts.Close()

	tss := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.String() == "/2015/11/26/vsiem-mirom-dlia-obshchiei-polzy/" {
			fh, err := os.Open("../extractor/testdata/vsiem-mirom-dlia-obshchiei-polzy.html")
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
	defer tss.Close()

	// happy path
	b, code := get(t, ts.URL+"/api/content/v1/parser"+
		fmt.Sprintf(`?url=%s/2015/11/26/vsiem-mirom-dlia-obshchiei-polzy/`, tss.URL))
	require.Equal(t, http.StatusOK, code)
	resp := extractor.Response{}
	err := json.Unmarshal([]byte(b), &resp)
	require.NoError(t, err)
	assert.NotEmpty(t, resp.Content)

	// no url
	b, code = get(t, ts.URL+"/api/content/v1/parser")
	require.Equal(t, http.StatusExpectationFailed, code)
	errResponse := rest.JSON{}
	err = json.Unmarshal([]byte(b), &errResponse)
	require.NoError(t, err)
	assert.Equal(t, "no url passed", errResponse["error"])

	// wrong url
	b, code = get(t, ts.URL+"/api/content/v1/parser?url=http://bad_url")
	assert.Equal(t, http.StatusBadRequest, code, b)

	// token
	srv.Token = "secret"
	// no token
	b, code = get(t, ts.URL+"/api/content/v1/parser"+
		fmt.Sprintf(`?url=%s/2015/11/26/vsiem-mirom-dlia-obshchiei-polzy/`, tss.URL))
	assert.Equal(t, http.StatusExpectationFailed, code)
	errResponse = rest.JSON{}
	err = json.Unmarshal([]byte(b), &errResponse)
	require.NoError(t, err)
	assert.Equal(t, "no token passed", errResponse["error"])

	// wrong token
	b, code = get(t, ts.URL+"/api/content/v1/parser"+
		fmt.Sprintf(`?url=%s/2015/11/26/vsiem-mirom-dlia-obshchiei-polzy/&token=wrong`, tss.URL))
	assert.Equal(t, http.StatusUnauthorized, code)
	errResponse = rest.JSON{}
	err = json.Unmarshal([]byte(b), &errResponse)
	require.NoError(t, err)
	assert.Equal(t, "wrong token passed", errResponse["error"])

	// right token
	b, code = get(t, ts.URL+"/api/content/v1/parser"+
		fmt.Sprintf(`?url=%s/2015/11/26/vsiem-mirom-dlia-obshchiei-polzy/&token=secret`, tss.URL))
	assert.Equal(t, http.StatusOK, code)
	assert.NotEmpty(t, b)
}

func TestServer_TargetStatus(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
			_, _ = w.Write([]byte("<html><head><title>Fine</title></head><body><p>This is a test article.</p></body></html>"))
		case "/moved":
			http.Redirect(w, r, "/gone", http.StatusFound)
		case "/gone":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("<html><head><title>404 Not Found</title></head><body><h1>404 Not Found</h1></body></html>"))
		case "/removed":
			w.WriteHeader(http.StatusGone)
			_, _ = w.Write([]byte("<html><head><title>410 Gone</title></head><body>gone</body></html>"))
		case "/broken":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("<html><head><title>Error</title></head><body>error</body></html>"))
		}
	}))
	defer target.Close()

	tests := []struct {
		name     string
		path     string
		wantJSON string // expected 424 body, empty for a page that is extracted
	}{
		{name: "200 is extracted", path: "/ok"},
		{name: "404", path: "/gone", wantJSON: `{"error": "%s/gone returned 404 Not Found", "target_status": 404}`},
		{name: "410", path: "/removed", wantJSON: `{"error": "%s/removed returned 410 Gone", "target_status": 410}`},
		{name: "500", path: "/broken", wantJSON: `{"error": "%s/broken returned 500 Internal Server Error", "target_status": 500}`},
		{name: "redirect to 404", path: "/moved", wantJSON: `{"error": "%s/gone returned 404 Not Found", "target_status": 404}`},
	}

	ts, _ := startupT(t)
	defer ts.Close()

	check := func(t *testing.T, status int, header http.Header, body, wantJSON string) {
		t.Helper()
		if wantJSON == "" {
			require.Equal(t, http.StatusOK, status, body)
			var res extractor.Response
			require.NoError(t, json.Unmarshal([]byte(body), &res))
			assert.Equal(t, "Fine", res.Title)
			return
		}
		require.Equal(t, http.StatusFailedDependency, status, body)
		assert.Equal(t, "application/json; charset=utf-8", header.Get("Content-Type"))
		assert.JSONEq(t, fmt.Sprintf(wantJSON, target.URL), body)
	}

	for _, tt := range tests {
		t.Run("parser "+tt.name, func(t *testing.T) {
			resp, err := http.Get(ts.URL + "/api/content/v1/parser?url=" + url.QueryEscape(target.URL+tt.path))
			require.NoError(t, err)
			b, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			check(t, resp.StatusCode, resp.Header, string(b), tt.wantJSON)
		})
		t.Run("extract "+tt.name, func(t *testing.T) {
			resp, err := post(t, ts.URL+"/api/extract", fmt.Sprintf(`{"url": %q}`, target.URL+tt.path))
			require.NoError(t, err)
			b, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			check(t, resp.StatusCode, resp.Header, string(b), tt.wantJSON)
		})
	}

	t.Run("parser with summary does not summarise or cache a dead page", func(t *testing.T) {
		client := &mocks.OpenAIClientMock{CreateChatCompletionFunc: summaryAnswer("summary of a 404 page")}
		summaries := &mocks.SummariesMock{
			GetFunc:  func(context.Context, string) (datastore.Summary, bool) { return datastore.Summary{}, false },
			SaveFunc: func(context.Context, datastore.Summary) error { return nil },
		}
		srv := Server{Token: "secret", Readability: extractor.UReadability{TimeOut: 5 * time.Second, SnippetSize: 300,
			OpenAI: client, Summaries: summaries}}
		rr := httptest.NewRecorder()
		srv.extractArticleEmulateReadability(rr, httptest.NewRequest("GET",
			"/api/content/v1/parser?token=secret&summary=true&url="+url.QueryEscape(target.URL+"/gone"), http.NoBody))
		check(t, rr.Code, rr.Header(), rr.Body.String(), `{"error": "%s/gone returned 404 Not Found", "target_status": 404}`)
		assert.Empty(t, client.CreateChatCompletionCalls())
		assert.Empty(t, summaries.GetCalls())
		assert.Empty(t, summaries.SaveCalls())
	})

	t.Run("token is not logged", func(t *testing.T) {
		var buf safeBuffer
		lgr.Setup(lgr.Out(&buf), lgr.Err(&buf), lgr.Debug)
		defer lgr.Setup()
		srv := Server{Token: "secret-token-value", Readability: extractor.UReadability{TimeOut: 5 * time.Second, SnippetSize: 300}}
		rr := httptest.NewRecorder()
		srv.extractArticleEmulateReadability(rr, httptest.NewRequest("GET",
			"/api/content/v1/parser?token=secret-token-value&url="+url.QueryEscape(target.URL+"/gone"), http.NoBody))
		require.Equal(t, http.StatusFailedDependency, rr.Code, rr.Body.String())
		assert.Contains(t, buf.String(), "/gone returned 404 Not Found", "the retriever logs the dead target")
		assert.NotContains(t, buf.String(), "secret-token-value")
	})

	t.Run("token is not logged with an error answer", func(t *testing.T) {
		busy := retrieverFunc(func(context.Context, string) (*extractor.RetrieveResult, error) {
			return nil, fmt.Errorf("cloudflare: %w: status 502", extractor.ErrUnavailable)
		})
		tests := []struct {
			name   string
			query  string // the token part of the query
			secret string // the token, which must not be logged
			want   int
			masked string // what the log shows in its place, empty when the pair is left out
		}{
			{name: "extraction failed", query: "token=secret-token-value", secret: "secret-token-value",
				want: http.StatusServiceUnavailable, masked: "token=********"},
			{name: "wrong token", query: "token=secret-token-valuX", secret: "secret-token-valuX",
				want: http.StatusUnauthorized, masked: "token=********"},
			{name: "key in capitals", query: "Token=secret-token-value", secret: "secret-token-value",
				want: http.StatusExpectationFailed, masked: "Token=********"},
			{name: "pair ending in a semicolon", query: "token=secret-token-value;", secret: "secret-token-value",
				want: http.StatusExpectationFailed},
			{name: "broken escape", query: "token=secret-token-value%", secret: "secret-token-value",
				want: http.StatusExpectationFailed},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				var buf safeBuffer
				lgr.Setup(lgr.Out(&buf), lgr.Err(&buf), lgr.Debug)
				defer lgr.Setup()
				srv := Server{Token: "secret-token-value", Readability: extractor.UReadability{TimeOut: 5 * time.Second,
					SnippetSize: 300, Retriever: busy}}
				rr := httptest.NewRecorder()
				srv.extractArticleEmulateReadability(rr, httptest.NewRequest("GET",
					"/api/content/v1/parser?"+tt.query+"&url="+url.QueryEscape(target.URL+"/page"), http.NoBody))
				require.Equal(t, tt.want, rr.Code, rr.Body.String())
				assert.Contains(t, buf.String(), "/api/content/v1/parser?", "the error answer is logged")
				if tt.masked != "" {
					assert.Contains(t, buf.String(), tt.masked, "the token is masked")
				}
				assert.NotContains(t, buf.String(), tt.secret)
			})
		}
	})

	t.Run("content-parsed-wrong does not ask for or store a rule", func(t *testing.T) {
		ts, srv := startupT(t)
		defer ts.Close()
		client := &mocks.OpenAIClientMock{CreateChatCompletionFunc: summaryAnswer(`{"selector": "h1"}`)}
		srv.Readability.OpenAI = client
		resp, err := post(t, ts.URL+"/api/content-parsed-wrong?url="+url.QueryEscape(target.URL+"/gone"), "")
		require.NoError(t, err)
		b, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		check(t, resp.StatusCode, resp.Header, string(b), `{"error": "%s/gone returned 404 Not Found", "target_status": 404}`)
		assert.Empty(t, client.CreateChatCompletionCalls())
		rules, ok := srv.Readability.Rules.(*mocks.RulesMock)
		require.True(t, ok)
		assert.Empty(t, rules.SaveIfAbsentCalls())
	})

	t.Run("preview shows the submitted failed urls and keeps the others", func(t *testing.T) {
		resp, err := postFormUrlencoded(t, ts.URL+"/api/preview",
			"content=&test_urls="+url.QueryEscape(target.URL+"/gone\n"+target.URL+"/moved\n"+target.URL+"/ok"))
		require.NoError(t, err)
		b, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		require.Equal(t, http.StatusOK, resp.StatusCode, string(b))
		assert.Contains(t, string(b), `<p class="preview__error">`+target.URL+"/gone: returned 404 Not Found</p>")
		assert.Contains(t, string(b), `<p class="preview__error">`+target.URL+"/moved: returned 404 Not Found</p>",
			"a redirected test url is shown as submitted")
		assert.Contains(t, string(b), "<summary>Fine</summary>")
		assert.NotContains(t, string(b), "<summary>404 Not Found</summary>")
	})
}

func TestServer_BinaryContent(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/pdf")
		_, _ = w.Write([]byte("%PDF-1.7 <html><head><title>Not an article</title></head></html>"))
	}))
	defer target.Close()

	ts, srv := startupT(t)
	defer ts.Close()

	body, code := get(t, ts.URL+"/api/content/v1/parser?url="+url.QueryEscape(target.URL+"/doc.pdf"))
	assert.Equal(t, http.StatusBadRequest, code, body)
	assert.JSONEq(t, `{"error": "can't extract content"}`, body)

	resp, err := post(t, ts.URL+"/api/extract", fmt.Sprintf(`{"url": %q}`, target.URL+"/doc.pdf"))
	require.NoError(t, err)
	b, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, http.StatusBadRequest, resp.StatusCode, string(b))
	assert.JSONEq(t, `{"error": "can't extract content"}`, string(b))

	client := &mocks.OpenAIClientMock{CreateChatCompletionFunc: summaryAnswer(`{"selector": "h1"}`)}
	srv.Readability.OpenAI = client
	resp, err = post(t, ts.URL+"/api/content-parsed-wrong?url="+url.QueryEscape(target.URL+"/doc.pdf"), "")
	require.NoError(t, err)
	b, err = io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, http.StatusBadRequest, resp.StatusCode, string(b))
	assert.JSONEq(t, `{"error": "can't extract content"}`, string(b))
	assert.Empty(t, client.CreateChatCompletionCalls())
}

func TestServer_RuleHappyFlow(t *testing.T) {
	ts, _ := startupT(t)
	defer ts.Close()
	randomDomainName := randStringBytesRmndr(42) + ".com"

	// save a rule
	r, err := postFormUrlencoded(t, ts.URL+"/api/rule", fmt.Sprintf(`domain=%s&content=test+content`, randomDomainName))
	require.NoError(t, err)
	rule := datastore.Rule{}
	err = json.NewDecoder(r.Body).Decode(&rule)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, r.StatusCode)
	require.NoError(t, r.Body.Close())
	assert.Equal(t, randomDomainName, rule.Domain)
	assert.Equal(t, "test content", rule.Content)
	ruleID := rule.ID.Hex()

	// get the rule we just saved
	b, code := get(t, ts.URL+"/edit/"+ruleID)
	assert.Equal(t, http.StatusOK, code)
	assert.Contains(t, b, rule.Domain)
	assert.Contains(t, b, rule.Content)

	// check the rule presence in "all" list
	b, code = get(t, ts.URL)
	assert.Equal(t, http.StatusOK, code)
	assert.Contains(t, b, rule.Domain)
	assert.Contains(t, b, rule.Content)

	// disable the rule
	r, err = post(t, ts.URL+"/api/toggle-rule/"+rule.ID.Hex(), "")
	require.NoError(t, err)
	// read body for error message
	body, err := io.ReadAll(r.Body)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, r.StatusCode, string(body))
	require.NoError(t, r.Body.Close())

	// get the rule by ID, should look the same as "Enabled" status is only visible on the main page
	b, code = get(t, ts.URL+"/edit/"+ruleID)
	assert.Equal(t, http.StatusOK, code)
	assert.Contains(t, b, rule.Domain)
	assert.Contains(t, b, rule.Content)

	// same disabled rule still should appear in the call to the main page
	b, code = get(t, ts.URL)
	assert.Equal(t, http.StatusOK, code)
	assert.Contains(t, b, rule.Domain)
	assert.Contains(t, b, rule.Content)

	// save the rule with new content, ID should remain the same
	r, err = postFormUrlencoded(t, ts.URL+"/api/rule", fmt.Sprintf(`domain=%s&content=new+content`, randomDomainName))
	require.NoError(t, err)
	rule = datastore.Rule{}
	err = json.NewDecoder(r.Body).Decode(&rule)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, r.StatusCode)
	require.NoError(t, r.Body.Close())
	assert.Equal(t, randomDomainName, rule.Domain)
	assert.Equal(t, "new content", rule.Content)
	assert.Equal(t, ruleID, rule.ID.Hex())
}

func TestServer_RuleFetchFlags(t *testing.T) {
	ts, _ := startupT(t)
	defer ts.Close()
	domain := randStringBytesRmndr(42) + ".com"

	save := func(form string) datastore.Rule {
		r, err := postFormUrlencoded(t, ts.URL+"/api/rule", "domain="+domain+"&content=article"+form)
		require.NoError(t, err)
		defer r.Body.Close()
		require.Equal(t, http.StatusOK, r.StatusCode)
		var rule datastore.Rule
		require.NoError(t, json.NewDecoder(r.Body).Decode(&rule))
		return rule
	}

	rule := save("&use_cloudflare=true&use_archive=true")
	assert.True(t, rule.UseCloudflare)
	assert.True(t, rule.UseArchive)
	b, code := get(t, ts.URL+"/edit/"+rule.ID.Hex())
	assert.Equal(t, http.StatusOK, code)
	assert.Contains(t, b, `name="use_archive" value="true" checked`, "the edit form shows the stored checkbox")

	rule = save("")
	assert.False(t, rule.UseCloudflare, "an unchecked box clears the flag")
	assert.False(t, rule.UseArchive, "an unchecked box clears the flag")
	b, _ = get(t, ts.URL+"/edit/"+rule.ID.Hex())
	assert.NotContains(t, b, `name="use_archive" value="true" checked`)
}

// retrieverFunc is a Retriever made of a function
type retrieverFunc func(ctx context.Context, reqURL string) (*extractor.RetrieveResult, error)

func (f retrieverFunc) Retrieve(ctx context.Context, reqURL string) (*extractor.RetrieveResult, error) {
	return f(ctx, reqURL)
}

func TestServer_PreviewUsesSubmittedArchiveFlag(t *testing.T) {
	ts, srv := startupT(t)
	defer ts.Close()
	archived := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("<html><head><title>Archived copy</title></head><body><article><p>Archived article text.</p></article></body></html>"))
	}))
	defer archived.Close()
	srv.Readability.Archive = retrieverFunc(func(ctx context.Context, reqURL string) (*extractor.RetrieveResult, error) {
		switch {
		case strings.HasSuffix(reqURL, "/missing"):
			return nil, fmt.Errorf("%w: %w of %s", extractor.ErrArchive, extractor.ErrNoArchivedCopy, reqURL)
		default:
			return (&extractor.HTTPRetriever{}).Retrieve(ctx, archived.URL)
		}
	})
	srv.Readability.Retriever = retrieverFunc(func(_ context.Context, reqURL string) (*extractor.RetrieveResult, error) {
		return nil, &extractor.TargetStatusError{URL: reqURL, Code: http.StatusForbidden, Status: "403 Forbidden"}
	})

	form := "test_urls=https://example.com/a%0Ahttps://example.com/missing&content=article&use_archive=true"
	resp, err := postFormUrlencoded(t, ts.URL+"/api/preview", form)
	require.NoError(t, err)
	b, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusOK, resp.StatusCode, string(b))
	assert.Contains(t, string(b), "Archived article text.", "the ticked checkbox applies before the rule is saved")
	assert.Contains(t, string(b), "https://example.com/missing: wayback machine: no archived copy of https://example.com/missing",
		"a page without an archived copy is listed")

	// a stored archive rule with the box unticked in the form: the preview fetches the page as saving would
	_, err = srv.Readability.Rules.Save(context.Background(), datastore.Rule{Domain: "example.com", UseArchive: true, Enabled: true})
	require.NoError(t, err)
	srv.Readability.Retriever = retrieverFunc(func(ctx context.Context, _ string) (*extractor.RetrieveResult, error) {
		return (&extractor.HTTPRetriever{}).Retrieve(ctx, archived.URL+"/live")
	})
	resp, err = postFormUrlencoded(t, ts.URL+"/api/preview", "test_urls=https://example.com/missing&content=")
	require.NoError(t, err)
	b, err = io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.NotContains(t, string(b), "no archived copy", "an unticked box is not overridden by the stored rule")
	assert.Contains(t, string(b), "Archived article text.", "the page is fetched directly")
}

func TestServer_ExtractArchiveUnavailable(t *testing.T) {
	ts, srv := startupT(t)
	defer ts.Close()
	srv.Readability.Archive = retrieverFunc(func(_ context.Context, reqURL string) (*extractor.RetrieveResult, error) {
		if strings.HasSuffix(reqURL, "/busy") {
			return nil, fmt.Errorf("%w: copy 20251207180745 of %s: %w: status 429", extractor.ErrArchive, reqURL,
				extractor.ErrUnavailable)
		}
		return nil, fmt.Errorf("%w: %w of %s", extractor.ErrArchive, extractor.ErrNoArchivedCopy, reqURL)
	})
	_, err := srv.Readability.Rules.Save(context.Background(), datastore.Rule{Domain: "example.com", UseArchive: true, Enabled: true})
	require.NoError(t, err)

	tests := []struct {
		path string
		want int
	}{
		{path: "/busy", want: http.StatusServiceUnavailable}, // asking again later may succeed
		{path: "/missing", want: http.StatusBadRequest},      // asking again won't help
	}
	for _, tt := range tests {
		t.Run("extract "+tt.path, func(t *testing.T) {
			resp, err := post(t, ts.URL+"/api/extract", fmt.Sprintf(`{"url": %q}`, "https://example.com"+tt.path))
			require.NoError(t, err)
			b, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			assert.Equal(t, tt.want, resp.StatusCode, string(b))
			assert.Contains(t, string(b), "can't extract content")
		})
		t.Run("parser "+tt.path, func(t *testing.T) {
			resp, err := http.Get(ts.URL + "/api/content/v1/parser?url=" + url.QueryEscape("https://example.com"+tt.path))
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			assert.Equal(t, tt.want, resp.StatusCode)
		})
	}
}

func TestServer_ExtractCloudflareUnavailable(t *testing.T) {
	ts, srv := startupT(t)
	defer ts.Close()
	cf := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			URL string `json:"url"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch {
		case strings.HasSuffix(req.URL, "/busy"):
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"success":false,"errors":[{"code":2001,"message":"Rate limit exceeded"}]}`))
		case strings.HasSuffix(req.URL, "/down"):
			w.WriteHeader(http.StatusBadGateway)
		default:
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"success":false,"errors":[{"code":10000,"message":"Authentication error"}]}`))
		}
	}))
	defer cf.Close()
	srv.Readability.CFRetriever = &extractor.CloudflareRetriever{AccountID: "test-account", APIToken: "test-token",
		BaseURL: cf.URL, Timeout: 5 * time.Second, MaxRetries: 1, RetryDelay: time.Millisecond}
	srv.Readability.CFRouteAll = true

	tests := []struct {
		path string
		want int
	}{
		{path: "/busy", want: http.StatusServiceUnavailable}, // Cloudflare limited the rate: asking again later may succeed
		{path: "/down", want: http.StatusServiceUnavailable}, // Cloudflare failed on its side
		{path: "/refused", want: http.StatusBadRequest},      // Cloudflare refused the request: asking again won't help
	}
	for _, tt := range tests {
		t.Run("extract "+tt.path, func(t *testing.T) {
			resp, err := post(t, ts.URL+"/api/extract", fmt.Sprintf(`{"url": %q}`, "https://example.com"+tt.path))
			require.NoError(t, err)
			b, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			assert.Equal(t, tt.want, resp.StatusCode, string(b))
			assert.Contains(t, string(b), "can't extract content")
		})
		t.Run("parser "+tt.path, func(t *testing.T) {
			resp, err := http.Get(ts.URL + "/api/content/v1/parser?url=" + url.QueryEscape("https://example.com"+tt.path))
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			assert.Equal(t, tt.want, resp.StatusCode)
		})
	}
}

func TestServer_RuleUnhappyFlow(t *testing.T) {
	ts, _ := startupT(t)
	defer ts.Close()

	// save without domain
	r, err := postFormUrlencoded(t, ts.URL+"/api/rule", "")
	require.NoError(t, err)
	body, err := io.ReadAll(r.Body)
	require.NoError(t, err)
	require.NoError(t, r.Body.Close())
	require.Equal(t, http.StatusBadRequest, r.StatusCode)
	assert.Equal(t, "Domain is required\n", string(body))

	// get supposed to fail
	_, code := get(t, ts.URL+"/api/rule")
	assert.Equal(t, http.StatusNotFound, code)

	// get rule by non-existent ID
	_, code = get(t, ts.URL+"/api/rule/nonexistent")
	assert.Equal(t, http.StatusNotFound, code)
}

func TestServer_FakeAuth(t *testing.T) {
	ts, _ := startupT(t)
	defer ts.Close()

	r, err := post(t, ts.URL+"/api/auth", `""`)
	require.NoError(t, err)
	body, err := io.ReadAll(r.Body)
	require.NoError(t, err)
	require.NoError(t, r.Body.Close())
	assert.Equal(t, http.StatusOK, r.StatusCode)
	assert.Contains(t, string(body), `"pong":`)
}

func TestServer_HandleIndex(t *testing.T) {
	ts, _ := startupT(t)
	defer ts.Close()
	randomDomainName := randStringBytesRmndr(42) + ".com"

	// add a test rule
	r, err := postFormUrlencoded(t, ts.URL+"/api/rule", fmt.Sprintf(`domain=%s&content=test+content`, randomDomainName))
	require.NoError(t, err)
	require.NoError(t, r.Body.Close())

	// test index page
	resp, err := http.Get(ts.URL + "/")
	require.NoError(t, err)
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)

	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Contains(t, string(body), randomDomainName)
	assert.Contains(t, string(body), "test content")
	assert.Contains(t, string(body), "Правила")
}

func TestServer_HandleAdd(t *testing.T) {
	ts, _ := startupT(t)
	defer ts.Close()

	// test add page
	resp, err := http.Get(ts.URL + "/add/")
	require.NoError(t, err)
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)

	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Contains(t, string(body), "Добавление правила")
	assert.Contains(t, string(body), `<form hx-post="/api/rule" hx-swap="none">`)
}

func TestServer_HandleEdit(t *testing.T) {
	ts, _ := startupT(t)
	defer ts.Close()

	randomDomainName := randStringBytesRmndr(42) + ".com"

	// add a test rule
	r, err := postFormUrlencoded(t, ts.URL+"/api/rule", fmt.Sprintf(`domain=%s&content=test+content`, randomDomainName))
	require.NoError(t, err)
	defer r.Body.Close()
	var rule datastore.Rule
	err = json.NewDecoder(r.Body).Decode(&rule)
	require.NoError(t, err)

	// test edit page
	resp, err := http.Get(ts.URL + "/edit/" + rule.ID.Hex())
	require.NoError(t, err)
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)

	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Contains(t, string(body), "Редактирование правила")
	assert.Contains(t, string(body), randomDomainName)
	assert.Contains(t, string(body), "test content")

	// test edit page for non-existing rule
	resp, err = http.Get(ts.URL + "/edit/non-existing")
	require.NoError(t, err)
	defer resp.Body.Close()

	body, err = io.ReadAll(resp.Body)
	require.NoError(t, err)

	assert.Equal(t, http.StatusNotFound, resp.StatusCode)
	assert.Contains(t, string(body), "Rule not found")
}

func TestServer_ToggleRule(t *testing.T) {
	ts, _ := startupT(t)
	defer ts.Close()
	randomDomainName := randStringBytesRmndr(42) + ".com"

	// add a test rule
	r, err := postFormUrlencoded(t, ts.URL+"/api/rule", fmt.Sprintf(`domain=%s&content=test+content`, randomDomainName))
	require.NoError(t, err)
	defer r.Body.Close()
	var rule datastore.Rule
	err = json.NewDecoder(r.Body).Decode(&rule)
	require.NoError(t, err)
	assert.Equal(t, randomDomainName, rule.Domain)
	assert.Equal(t, "test content", rule.Content)
	assert.True(t, rule.Enabled)

	// toggle rule (disable)
	r, err = post(t, ts.URL+"/api/toggle-rule/"+rule.ID.Hex(), "")
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, r.StatusCode)

	body, err := io.ReadAll(r.Body)
	require.NoError(t, err)
	require.NoError(t, r.Body.Close())
	assert.Contains(t, string(body), `class="rules__row rules__row_disabled"`, string(body))

	// toggle rule again (enable)
	r, err = post(t, ts.URL+"/api/toggle-rule/"+rule.ID.Hex(), "")
	require.NoError(t, err)

	assert.Equal(t, http.StatusOK, r.StatusCode)

	body, err = io.ReadAll(r.Body)
	require.NoError(t, err)
	require.NoError(t, r.Body.Close())
	assert.NotContains(t, string(body), `class="rules__row rules__row_disabled"`)
}

func TestServer_ToggleRuleNotFound(t *testing.T) {
	ts, _ := startupT(t)
	defer ts.Close()

	// toggle rule (disable)
	r, err := post(t, ts.URL+"/api/toggle-rule/non-existing", "")
	require.NoError(t, err)
	assert.Equal(t, http.StatusNotFound, r.StatusCode)

	body, err := io.ReadAll(r.Body)
	require.NoError(t, err)
	require.NoError(t, r.Body.Close())
	assert.Contains(t, string(body), `Rule not found`, string(body))
}

func TestServer_SaveRule(t *testing.T) {
	ts, _ := startupT(t)
	defer ts.Close()

	randomDomainName := randStringBytesRmndr(42) + ".com"

	// test saving a new rule
	resp, err := postFormUrlencoded(t, ts.URL+"/api/rule", fmt.Sprintf(`domain=%s&content=test+content&author=test+author`, randomDomainName))
	require.NoError(t, err)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "/", resp.Header.Get("HX-Redirect"))

	// test updating an existing rule
	var rule datastore.Rule
	err = json.NewDecoder(resp.Body).Decode(&rule)
	require.NoError(t, err)

	updatedRule := fmt.Sprintf(`id=%s&domain=%s&content=updated+content&author=updated+author`, rule.ID.Hex(), randomDomainName)
	resp, err = postFormUrlencoded(t, ts.URL+"/api/rule", updatedRule)

	require.NoError(t, err)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "/", resp.Header.Get("HX-Redirect"))

	// verify the rule was updated
	b, code := get(t, ts.URL)
	assert.Equal(t, http.StatusOK, code)
	assert.Contains(t, b, "updated content")

	b, code = get(t, ts.URL+"/edit/"+rule.ID.Hex())
	assert.Equal(t, http.StatusOK, code)
	assert.Contains(t, b, rule.Domain)
	assert.NotContains(t, b, rule.Content)
	assert.Contains(t, b, "updated content")
	assert.Contains(t, b, "updated author")

	// try to save a rule with the new domain, supposed to fail as ID should be different and can't be altered
	updatedRule = fmt.Sprintf(`id=%s&domain=another_domain&content=updated+content&author=updated+author`, rule.ID.Hex())
	resp, err = postFormUrlencoded(t, ts.URL+"/api/rule", updatedRule)
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusInternalServerError, resp.StatusCode)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Contains(t, string(body), "duplicate")

	// 10Mb body supposed to hit the form parsing limit
	resp, err = postFormUrlencoded(t, ts.URL+"/api/rule", "domain="+strings.Repeat("a", 10*1024*1024))
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
	body, err = io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Contains(t, string(body), "Failed to parse form")
}

func TestServer_SaveRuleTrimsLines(t *testing.T) {
	ts, _ := startupT(t)
	defer ts.Close()

	domain := randStringBytesRmndr(42) + ".com"
	// browsers submit textarea content with \r\n line endings and often a trailing blank line;
	// %0D%0A is the url-encoded \r\n, %0A a bare \n
	body := "domain=" + domain +
		"&content=article" +
		"&match_url=a.com%0D%0Ab.com%0D%0A%0D%0A" +
		"&test_urls=http://x.com%0D%0A%0D%0Ahttp://y.com%0A"
	resp, err := postFormUrlencoded(t, ts.URL+"/api/rule", body)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)

	var rule datastore.Rule
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&rule))
	assert.Equal(t, []string{"a.com", "b.com"}, rule.MatchURLs, "no \\r suffixes or empty entries")
	assert.Equal(t, []string{"http://x.com", "http://y.com"}, rule.TestURLs)
}

func TestServer_Preview(t *testing.T) {
	ts, _ := startupT(t)
	defer ts.Close()

	tss := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.String() == "/2015/11/26/vsiem-mirom-dlia-obshchiei-polzy/" {
			fh, err := os.Open("../extractor/testdata/vsiem-mirom-dlia-obshchiei-polzy.html")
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
	defer tss.Close()

	// happy path with no rule
	resp, err := postFormUrlencoded(t, ts.URL+"/api/preview",
		fmt.Sprintf(`test_urls=%s/2015/11/26/vsiem-mirom-dlia-obshchiei-polzy/&content=`, tss.URL))
	require.NoError(t, err)
	b, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(b))
	require.NoError(t, resp.Body.Close())
	assert.Contains(t, string(b), "<summary>Всем миром для общей пользы • Umputun тут был</summary>")

	// happy path with custom rule
	resp, err = postFormUrlencoded(t, ts.URL+"/api/preview",
		fmt.Sprintf(`test_urls=%s/2015/11/26/vsiem-mirom-dlia-obshchiei-polzy/&content=article`, tss.URL))
	require.NoError(t, err)
	b, err = io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(b))
	require.NoError(t, resp.Body.Close())
	assert.Contains(t, string(b), "Всем миром для общей пользы")

	// no URL
	resp, err = post(t, ts.URL+"/api/preview", "")
	require.NoError(t, err)
	b, err = io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(b))
	require.NoError(t, resp.Body.Close())
	assert.Contains(t, string(b), "No preview results available.")

	// 10Mb body supposed to hit the form parsing limit
	resp, err = postFormUrlencoded(t, ts.URL+"/api/preview", "domain="+strings.Repeat("a", 10*1024*1024))
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
	b, err = io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Contains(t, string(b), "Failed to parse form")
}

func TestServer_PreviewAppliesExcludes(t *testing.T) {
	ts, _ := startupT(t)
	defer ts.Close()

	tss := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<html><head><title>Post</title></head><body><article><p>Article text.</p>` +
			`<div class="t-meta">Posted by someone</div><footer>Share this</footer></article></body></html>`))
	}))
	defer tss.Close()

	form := url.Values{"test_urls": {tss.URL + "/a"}, "content": {"article"}, "excludes": {".t-meta\r\nfooter\r\n"}}
	resp, err := postFormUrlencoded(t, ts.URL+"/api/preview", form.Encode())
	require.NoError(t, err)
	b, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusOK, resp.StatusCode, string(b))

	assert.Contains(t, string(b), "Article text.")
	assert.NotContains(t, string(b), "Posted by someone")
	assert.NotContains(t, string(b), "Share this")
}

func TestServer_PreviewSummaryIsEscaped(t *testing.T) {
	ts, srv := startupT(t)
	defer ts.Close()
	srv.Readability.OpenAI = &mocks.OpenAIClientMock{CreateChatCompletionFunc: summaryAnswer("first line\n<script>alert(1)</script>")}

	tss := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("<html><body><article><p>Some article text for the preview.</p></article></body></html>"))
	}))
	defer tss.Close()

	resp, err := postFormUrlencoded(t, ts.URL+"/api/preview", "test_urls="+tss.URL+"/a&content=")
	require.NoError(t, err)
	b, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusOK, resp.StatusCode, string(b))

	assert.Contains(t, string(b), "Сводка:")
	assert.Contains(t, string(b), "first line\n&lt;script&gt;alert(1)&lt;/script&gt;")
	assert.NotContains(t, string(b), "<script>alert(1)</script>")
}

func TestServer_PreviewRichIsSanitized(t *testing.T) {
	ts, _ := startupT(t)
	defer ts.Close()

	tss := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<html><head><title>Hostile</title></head><body><article><p>Article text.</p>` +
			`<script>alert(1)</script><img src="/pic.png" onerror="alert(2)"><a href="javascript:alert(3)">link</a>` +
			`<p style="background:url(x)" onclick="alert(4)">styled</p><iframe src="/frame"></iframe>` +
			`<table><tr><td rowspan="2">cell</td><td>b</td></tr><tr><td>c</td></tr></table>` +
			`<figure><figcaption>caption</figcaption></figure>` +
			`<img class="lazy" src="/placeholder.gif"><noscript><img src="/real.jpg" alt="pic"></noscript>` +
			`<template><p>template text</p></template></article></body></html>`))
	}))
	defer tss.Close()

	// a custom rule returns the page's own markup, unlike the general parser
	resp, err := postFormUrlencoded(t, ts.URL+"/api/preview", "test_urls="+tss.URL+"/a&content=article")
	require.NoError(t, err)
	b, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusOK, resp.StatusCode, string(b))
	body := string(b)

	for _, bad := range []string{"<script>alert(1)", "onerror", "javascript:", "onclick", "style=", "<iframe"} {
		assert.NotContains(t, body, bad)
	}
	assert.Contains(t, body, "<p>Article text.</p>")
	assert.Contains(t, body, `<img src="`+tss.URL+`/pic.png"/>`)
	assert.Contains(t, body, `<td rowspan="2">cell</td>`)

	// the rich block alone: the plain-text fields carry the page's text, escaped
	_, rich, ok := strings.Cut(body, "Полный контент с тегами:</div>")
	require.True(t, ok)
	rich, _, ok = strings.Cut(rich, "Текстовый контент:")
	require.True(t, ok)
	assert.NotContains(t, rich, "real.jpg", "noscript content is dropped, not shown as text")
	assert.NotContains(t, rich, "template text")
	assert.Contains(t, body, "<figcaption>caption</figcaption>")
}

func TestPreviewHTML(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "table rows selected without their table", in: `<tbody><tr><td rowspan="2">a</td><td>b</td></tr><tr><td>c</td></tr></tbody>`,
			want: `<tbody><tr><td rowspan="2">a</td><td>b</td></tr><tr><td>c</td></tr></tbody>`},
		{name: "list numbering kept", in: `<ol start="4"><li>Review</li><li value="9">Publish</li></ol>`,
			want: `<ol start="4"><li>Review</li><li value="9">Publish</li></ol>`},
		{name: "noscript dropped with its markup", in: `<p>a</p><noscript><img src="https://x/real.jpg"></noscript><p>b</p>`, want: `<p>a</p><p>b</p>`},
		{name: "nested template dropped", in: `<p>a</p><template><div><template><p>x</p></template></div></template><p>b</p>`,
			want: `<p>a</p><p>b</p>`},
		{name: "script and handlers removed", in: `<p onclick="x()">a</p><script>alert(1)</script>`, want: `<p>a</p>`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, string(previewHTML(tt.in)))
		})
	}
}

func TestServer_ExtractWithSummary(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("<html><body><p>This is a test article.</p></body></html>"))
	}))
	defer ts.Close()

	tests := []struct {
		name           string
		serverToken    string
		token          string
		summary        bool
		withOpenAI     bool
		expectedStatus int
		expectedError  string
	}{
		{name: "summary, no OpenAI client", serverToken: "secret", token: "secret", summary: true,
			expectedStatus: http.StatusBadRequest, expectedError: "OpenAI key is not set"},
		{name: "summary, no token passed", serverToken: "secret", summary: true, withOpenAI: true,
			expectedStatus: http.StatusExpectationFailed, expectedError: "no token passed"},
		{name: "summary, wrong token", serverToken: "secret", token: "wrong", summary: true, withOpenAI: true,
			expectedStatus: http.StatusUnauthorized, expectedError: "wrong token passed"},
		{
			// auth must complete before the summary pre-checks, otherwise a wrong token
			// learns whether an OpenAI key is configured
			name: "summary, wrong token, no OpenAI client", serverToken: "secret", token: "wrong", summary: true,
			expectedStatus: http.StatusUnauthorized, expectedError: "wrong token passed",
		},
		{name: "summary, server has no token", token: "any", summary: true, withOpenAI: true,
			expectedStatus: http.StatusBadRequest, expectedError: "summary generation requires token, but token is not set for the server"},
		{name: "no summary, server has no token", expectedStatus: http.StatusOK},
		{name: "no summary, valid token", serverToken: "secret", token: "secret", withOpenAI: true, expectedStatus: http.StatusOK},
		{name: "summary, valid token", serverToken: "secret", token: "secret", summary: true, withOpenAI: true,
			expectedStatus: http.StatusOK},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := &mocks.OpenAIClientMock{CreateChatCompletionFunc: summaryAnswer("This is a summary of the article.")}
			srv := Server{Readability: extractor.UReadability{TimeOut: 30 * time.Second, SnippetSize: 300}, Token: tt.serverToken}
			if tt.withOpenAI {
				srv.Readability.OpenAI = client
			}

			u := "/api/content/v1/parser?url=" + ts.URL
			if tt.token != "" {
				u += "&token=" + tt.token
			}
			if tt.summary {
				u += "&summary=true"
			}
			rr := httptest.NewRecorder()
			srv.extractArticleEmulateReadability(rr, httptest.NewRequest("GET", u, http.NoBody))
			require.Equal(t, tt.expectedStatus, rr.Code, rr.Body.String())

			if tt.expectedError != "" {
				var errResp map[string]string
				require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &errResp))
				assert.Equal(t, tt.expectedError, errResp["error"])
				assert.Empty(t, client.CreateChatCompletionCalls())
				return
			}
			var res extractor.Response
			require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &res))
			assert.NotEmpty(t, res.Content)
			if tt.summary {
				assert.Equal(t, "This is a summary of the article.", res.Summary)
				return
			}
			assert.Empty(t, res.Summary)
			assert.Empty(t, client.CreateChatCompletionCalls())
		})
	}
}

func TestServer_SummaryBudget(t *testing.T) {
	orig := openAIBudget
	openAIBudget = 200 * time.Millisecond
	t.Cleanup(func() { openAIBudget = orig })

	// a model that answers only after 2s, or gives up when its context ends
	slowModel := func(ctx context.Context, _ openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error) {
		select {
		case <-ctx.Done():
			return openai.ChatCompletionResponse{}, ctx.Err()
		case <-time.After(2 * time.Second):
			return summaryAnswer("late")(ctx, openai.ChatCompletionRequest{})
		}
	}
	article := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("<html><body><article><p>Some article text for the budget test.</p></article></body></html>"))
	}))
	defer article.Close()

	t.Run("parser gives up when the budget runs out", func(t *testing.T) {
		client := &mocks.OpenAIClientMock{CreateChatCompletionFunc: slowModel}
		srv := Server{Readability: extractor.UReadability{TimeOut: 30 * time.Second, SnippetSize: 300, OpenAI: client}, Token: "secret"}

		st := time.Now()
		rr := httptest.NewRecorder()
		srv.extractArticleEmulateReadability(rr, httptest.NewRequest("GET", "/api/content/v1/parser?token=secret&summary=true&url="+article.URL, http.NoBody))
		assert.Less(t, time.Since(st), time.Second)
		assert.Equal(t, http.StatusInternalServerError, rr.Code, rr.Body.String())
		assert.Len(t, client.CreateChatCompletionCalls(), 1)
	})

	t.Run("preview skips summaries once the budget runs out", func(t *testing.T) {
		ts, srv := startupT(t)
		defer ts.Close()
		client := &mocks.OpenAIClientMock{CreateChatCompletionFunc: slowModel}
		srv.Readability.OpenAI = client

		st := time.Now()
		resp, err := postFormUrlencoded(t, ts.URL+"/api/preview", "test_urls="+article.URL+"/a%0A"+article.URL+"/b&content=")
		require.NoError(t, err)
		b, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		require.Equal(t, http.StatusOK, resp.StatusCode, string(b))
		assert.Less(t, time.Since(st), time.Second)
		assert.Len(t, client.CreateChatCompletionCalls(), 1, "second URL must not start a model call")
		assert.Equal(t, 2, strings.Count(string(b), `class="preview-item"`), "both previews still render")
		assert.NotContains(t, string(b), "Сводка:")
	})

	t.Run("preview extractions spend the budget before any summary", func(t *testing.T) {
		slowArticle := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			time.Sleep(100 * time.Millisecond)
			_, _ = w.Write([]byte("<html><body><article><p>Some article text for the budget test.</p></article></body></html>"))
		}))
		defer slowArticle.Close()
		ts, srv := startupT(t)
		defer ts.Close()
		client := &mocks.OpenAIClientMock{CreateChatCompletionFunc: slowModel}
		srv.Readability.OpenAI = client

		urls := slowArticle.URL + "/a%0A" + slowArticle.URL + "/b%0A" + slowArticle.URL + "/c"
		resp, err := postFormUrlencoded(t, ts.URL+"/api/preview", "test_urls="+urls+"&content=")
		require.NoError(t, err)
		b, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		require.Equal(t, http.StatusOK, resp.StatusCode, string(b))
		assert.Equal(t, 3, strings.Count(string(b), `class="preview-item"`))
		assert.Empty(t, client.CreateChatCompletionCalls(), "300ms of extraction exceeds the 200ms budget, so no summary may start")
	})
}

func TestServer_PreviewDeadline(t *testing.T) {
	orig := previewDeadline
	previewDeadline = 200 * time.Millisecond
	t.Cleanup(func() { previewDeadline = orig })

	// /a answers at once, the others only after the deadline has passed
	slowArticle := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/a" {
			select {
			case <-r.Context().Done():
				return
			case <-time.After(2 * time.Second):
			}
		}
		_, _ = w.Write([]byte("<html><body><article><p>Some article text for the deadline test.</p></article></body></html>"))
	}))
	defer slowArticle.Close()
	ts, _ := startupT(t)
	defer ts.Close()

	st := time.Now()
	urls := slowArticle.URL + "/a%0A" + slowArticle.URL + "/b%0A" + slowArticle.URL + "/c"
	resp, err := postFormUrlencoded(t, ts.URL+"/api/preview", "test_urls="+urls+"&content=")
	require.NoError(t, err)
	b, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusOK, resp.StatusCode, string(b))
	assert.Less(t, time.Since(st), time.Second, "extraction stops at the deadline")
	assert.Equal(t, 1, strings.Count(string(b), `class="preview-item"`), "the URL extracted in time still renders")
	assert.Contains(t, string(b), slowArticle.URL+"/b: not checked, preview time limit reached")
	assert.Contains(t, string(b), slowArticle.URL+"/c: not checked, preview time limit reached")
}

func TestServer_ContentParsedWrong(t *testing.T) {
	article := strings.Repeat("The quick brown fox jumps over the lazy dog. ", 12)
	thread := strings.Repeat("Well, I think so, but then again, who knows, maybe not, and yet here we are, arguing about it, again. ", 6)
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `<html><head><title>Story</title></head><body><div id="page"><ul class="menu"><li>Home</li></ul>
<div class="copy"><p>%[1]s</p><p>%[1]s</p><p>%[1]s</p></div><div class="thread"><p>%[2]s</p><p>%[2]s</p><p>%[2]s</p><p>%[2]s</p></div></div></body></html>`,
			article, thread)
	}))
	defer page.Close()

	suggest := func(t *testing.T, ts *httptest.Server, query string) (status int, body string) {
		t.Helper()
		resp, err := post(t, ts.URL+"/api/content-parsed-wrong"+query, "")
		require.NoError(t, err)
		b, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		return resp.StatusCode, string(b)
	}

	t.Run("requires credentials", func(t *testing.T) {
		ts, srv := startupT(t)
		defer ts.Close()
		client := &mocks.OpenAIClientMock{CreateChatCompletionFunc: summaryAnswer(`{"selector": "div.copy"}`)}
		srv.Readability.OpenAI = client

		resp, err := http.Post(ts.URL+"/api/content-parsed-wrong?url="+page.URL, "", http.NoBody)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
		assert.Empty(t, client.CreateChatCompletionCalls())
	})

	t.Run("url is required", func(t *testing.T) {
		ts, srv := startupT(t)
		defer ts.Close()
		srv.Readability.OpenAI = &mocks.OpenAIClientMock{CreateChatCompletionFunc: summaryAnswer(`{"selector": "div.copy"}`)}
		status, body := suggest(t, ts, "")
		assert.Equal(t, http.StatusBadRequest, status, body)
		assert.Contains(t, body, "url parameter is required")
	})

	t.Run("no OpenAI client", func(t *testing.T) {
		ts, _ := startupT(t)
		defer ts.Close()
		status, body := suggest(t, ts, "?url="+page.URL)
		assert.Equal(t, http.StatusBadRequest, status, body)
		assert.Contains(t, body, "OpenAI key is not set")
	})

	t.Run("suggestion is returned and stored as a disabled rule", func(t *testing.T) {
		ts, srv := startupT(t)
		defer ts.Close()
		srv.Readability.OpenAI = &mocks.OpenAIClientMock{CreateChatCompletionFunc: summaryAnswer(`{"selector": "div.copy"}`)}

		status, body := suggest(t, ts, "?url="+page.URL)
		require.Equal(t, http.StatusOK, status, body)
		var res extractor.Suggestion
		require.NoError(t, json.Unmarshal([]byte(body), &res))
		assert.Equal(t, "div.copy", res.Selector)
		assert.True(t, res.Saved)
		assert.Contains(t, res.Response.Content, "The quick brown fox")
		assert.NotContains(t, res.Response.Content, "Well, I think so")

		rules := srv.Readability.Rules.All(context.Background())
		require.Len(t, rules, 1)
		assert.Equal(t, "div.copy", rules[0].Content)
		assert.False(t, rules[0].Enabled)
		_, found := srv.Readability.Rules.Get(context.Background(), page.URL)
		assert.False(t, found, "readers must not get the rule before it is enabled")
	})

	t.Run("no usable selector", func(t *testing.T) {
		ts, srv := startupT(t)
		defer ts.Close()
		srv.Readability.OpenAI = &mocks.OpenAIClientMock{CreateChatCompletionFunc: summaryAnswer(`{"selector": "div.nothing"}`)}
		status, body := suggest(t, ts, "?url="+page.URL)
		assert.Equal(t, http.StatusUnprocessableEntity, status, body)
		assert.Empty(t, srv.Readability.Rules.All(context.Background()))
	})

	t.Run("model error", func(t *testing.T) {
		ts, srv := startupT(t)
		defer ts.Close()
		srv.Readability.OpenAI = &mocks.OpenAIClientMock{CreateChatCompletionFunc: func(context.Context, openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error) {
			return openai.ChatCompletionResponse{}, errors.New("401 unauthorized")
		}}
		status, body := suggest(t, ts, "?url="+page.URL)
		assert.Equal(t, http.StatusInternalServerError, status, body)
		assert.Contains(t, body, "can't suggest a rule")
	})

	t.Run("gives up when the budget runs out", func(t *testing.T) {
		orig := openAIBudget
		openAIBudget = 200 * time.Millisecond
		t.Cleanup(func() { openAIBudget = orig })

		ts, srv := startupT(t)
		defer ts.Close()
		client := &mocks.OpenAIClientMock{CreateChatCompletionFunc: func(ctx context.Context, _ openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error) {
			select {
			case <-ctx.Done():
				return openai.ChatCompletionResponse{}, ctx.Err()
			case <-time.After(2 * time.Second):
				return summaryAnswer(`{"selector": "div.copy"}`)(ctx, openai.ChatCompletionRequest{})
			}
		}}
		srv.Readability.OpenAI = client

		st := time.Now()
		status, body := suggest(t, ts, "?url="+page.URL)
		assert.Less(t, time.Since(st), time.Second)
		assert.Equal(t, http.StatusInternalServerError, status, body)
		assert.Len(t, client.CreateChatCompletionCalls(), 1, "no further attempts once the budget is gone")
		assert.Empty(t, srv.Readability.Rules.All(context.Background()))
	})
}

func summaryAnswer(text string) func(context.Context, openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error) {
	return func(context.Context, openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error) {
		return openai.ChatCompletionResponse{Choices: []openai.ChatCompletionChoice{{Message: openai.ChatCompletionMessage{Content: text}}}}, nil
	}
}

func get(t *testing.T, url string) (response string, statusCode int) {
	r, err := http.Get(url)
	require.NoError(t, err)
	body, err := io.ReadAll(r.Body)
	require.NoError(t, err)
	require.NoError(t, r.Body.Close())
	return string(body), r.StatusCode
}

func post(t *testing.T, url, body string) (*http.Response, error) {
	client := &http.Client{Timeout: 5 * time.Second}
	req, err := http.NewRequest("POST", url, strings.NewReader(body))
	require.NoError(t, err)
	req.SetBasicAuth("admin", "password")
	return client.Do(req)
}

func postFormUrlencoded(t *testing.T, url, body string) (*http.Response, error) {
	client := &http.Client{Timeout: 5 * time.Second}
	req, err := http.NewRequest("POST", url, strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetBasicAuth("admin", "password")
	return client.Do(req)
}

// safeBuffer is a bytes.Buffer safe for the concurrent writes of a logger
type safeBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *safeBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *safeBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// startupT runs fully configured testing server with in-memory rules store
func startupT(t *testing.T) (*httptest.Server, *Server) {
	t.Helper()

	srv := Server{
		Readability: extractor.UReadability{
			TimeOut:     30 * time.Second,
			SnippetSize: 300,
			Rules:       newRulesStoreMock(),
		},
		Credentials: map[string]string{"admin": "password"},
		Version:     "dev-test",
	}

	webDir := "../web"
	templates := template.Must(template.ParseGlob(filepath.Join(webDir, "components", "*.gohtml")))
	srv.indexPage = template.Must(template.Must(templates.Clone()).ParseFiles(filepath.Join(webDir, "index.gohtml")))
	srv.rulePage = template.Must(template.Must(templates.Clone()).ParseFiles(filepath.Join(webDir, "rule.gohtml")))

	return httptest.NewServer(srv.routes(webDir)), &srv
}

// newRulesStoreMock creates a moq-generated RulesMock with in-memory CRUD behavior
func newRulesStoreMock() *mocks.RulesMock {
	var mu sync.Mutex
	var rules []datastore.Rule

	return &mocks.RulesMock{
		GetFunc: func(_ context.Context, rURL string) (datastore.Rule, bool) {
			mu.Lock()
			defer mu.Unlock()
			u, err := url.Parse(rURL)
			if err != nil {
				return datastore.Rule{}, false
			}
			for _, r := range rules {
				if r.Domain == u.Host && r.Enabled {
					return r, true
				}
			}
			return datastore.Rule{}, false
		},
		GetByIDFunc: func(_ context.Context, id bson.ObjectID) (datastore.Rule, bool) {
			mu.Lock()
			defer mu.Unlock()
			for _, r := range rules {
				if r.ID == id {
					return r, true
				}
			}
			return datastore.Rule{}, false
		},
		SaveFunc: func(_ context.Context, rule datastore.Rule) (datastore.Rule, error) {
			mu.Lock()
			defer mu.Unlock()
			// upsert by domain
			for i, r := range rules {
				if r.Domain == rule.Domain {
					if rule.ID != bson.NilObjectID && rule.ID != r.ID {
						return rule, fmt.Errorf("the (immutable) field '_id' was found to have been altered")
					}
					rule.ID = r.ID
					rules[i] = rule
					return rule, nil
				}
			}
			// insert new, check for duplicate _id
			if rule.ID != bson.NilObjectID {
				for _, r := range rules {
					if r.ID == rule.ID {
						return rule, fmt.Errorf("E11000 duplicate key error")
					}
				}
			} else {
				rule.ID = bson.NewObjectID()
			}
			rules = append(rules, rule)
			return rule, nil
		},
		SaveIfAbsentFunc: func(_ context.Context, rule datastore.Rule) (bool, error) {
			mu.Lock()
			defer mu.Unlock()
			for _, r := range rules {
				if r.Domain == rule.Domain {
					return false, nil
				}
			}
			rule.ID = bson.NewObjectID()
			rules = append(rules, rule)
			return true, nil
		},
		DisableFunc: func(_ context.Context, id bson.ObjectID) error {
			mu.Lock()
			defer mu.Unlock()
			for i, r := range rules {
				if r.ID == id {
					rules[i].Enabled = false
					return nil
				}
			}
			return fmt.Errorf("rule not found")
		},
		AllFunc: func(_ context.Context) []datastore.Rule {
			mu.Lock()
			defer mu.Unlock()
			result := make([]datastore.Rule, len(rules))
			copy(result, rules)
			return result
		},
	}
}

// thanks to https://stackoverflow.com/a/31832326/961092
func randStringBytesRmndr(n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = letterBytes[rand.Int64()%int64(len(letterBytes))]
	}
	return string(b)
}

func TestServer_ExtractHTML(t *testing.T) {
	ts, _ := startupT(t)
	defer ts.Close()
	// the page's site answers every picture with 404 at once, nothing goes out to the internet
	site := httptest.NewServer(http.NotFoundHandler())
	defer site.Close()
	pageURL := site.URL + "/2015/09/25/poiezdka-s-apple-maps/"
	page, err := os.ReadFile("../extractor/testdata/poiezdka-s-apple-maps.html")
	require.NoError(t, err)
	const secret = "paid-subscriber-only-paragraph-7f3a"
	html := "<!-- " + secret + " -->" + string(page) // at the start, where a logged body would show it
	reqBody, err := json.Marshal(map[string]string{"url": pageURL, "html": html})
	require.NoError(t, err)

	t.Run("article from the supplied page, body kept out of the log", func(t *testing.T) {
		var buf safeBuffer
		lgr.Setup(lgr.Out(&buf), lgr.Err(&buf))
		defer lgr.Setup()
		resp, err := post(t, ts.URL+"/api/extract-html", string(reqBody))
		require.NoError(t, err)
		b, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		require.Equal(t, http.StatusOK, resp.StatusCode, string(b))
		res := extractor.Response{}
		require.NoError(t, json.Unmarshal(b, &res))
		assert.Equal(t, pageURL, res.URL)
		assert.Equal(t, strings.TrimPrefix(site.URL, "http://"), res.Domain)
		assert.Contains(t, res.Title, "Apple Maps")
		assert.Contains(t, res.Content, "Apple Maps")
		assert.Contains(t, buf.String(), "/api/extract-html", "the request itself is logged")
		assert.NotContains(t, buf.String(), secret, "the page is not")
	})

	t.Run("other requests keep their body in the log", func(t *testing.T) {
		var buf safeBuffer
		lgr.Setup(lgr.Out(&buf), lgr.Err(&buf))
		defer lgr.Setup()
		ts, _ := startupT(t) // a server of its own: the router keeps the logger set up at its first request
		defer ts.Close()
		// the marker is in a field nothing else reads, so only the request logger can write it
		resp, err := post(t, ts.URL+"/api/extract", `{"url": "http://bad_url/", "note": "logged-body-marker"}`)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		assert.Contains(t, buf.String(), "logged-body-marker")
	})

	tests := []struct {
		name string
		body string
		code int
	}{
		{name: "not json", body: "wrong_body", code: http.StatusBadRequest},
		{name: "no url", body: `{"html": "<p>text</p>"}`, code: http.StatusBadRequest},
		{name: "no html", body: `{"url": "https://example.com/"}`, code: http.StatusBadRequest},
		{name: "blank html", body: `{"url": "https://example.com/", "html": " \n "}`, code: http.StatusBadRequest},
		{name: "not a page url", body: `{"url": "file:///etc/passwd", "html": "<p>text</p>"}`, code: http.StatusBadRequest},
		{name: "port without host", body: `{"url": "https://:443/article", "html": "<p>text</p>"}`, code: http.StatusBadRequest},
		{name: "too large", body: `{"url": "https://example.com/", "html": "` + strings.Repeat("a", 16<<20) + `"}`,
			code: http.StatusRequestEntityTooLarge},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp, err := post(t, ts.URL+"/api/extract-html", tt.body)
			require.NoError(t, err)
			b, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			assert.Equal(t, tt.code, resp.StatusCode, string(b))
		})
	}
}

func TestHideToken(t *testing.T) {
	r := httptest.NewRequest("GET", "/api/content/v1/parser?token=secret&url=https%3A%2F%2Fexample.com", http.NoBody)
	masked := hideToken(r)
	assert.Equal(t, "********", masked.URL.Query().Get("token"))
	assert.Equal(t, "https://example.com", masked.URL.Query().Get("url"))
	assert.Equal(t, "token=secret&url=https%3A%2F%2Fexample.com", r.URL.RawQuery, "the request itself keeps its token")
	assert.Equal(t, "secret", r.URL.Query().Get("token"))

	plain := httptest.NewRequest("GET", "/api/content/v1/parser", http.NoBody)
	assert.Same(t, plain, hideToken(plain), "a request without a query is passed on as it is")
}
