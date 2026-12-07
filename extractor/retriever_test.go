package extractor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHTTPRetriever_Retrieve(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
			assert.Equal(t, userAgent, r.Header.Get("User-Agent"), "should send Safari user-agent")
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte("<html><body>hello</body></html>"))
		case "/redirect-start":
			http.Redirect(w, r, "/redirect-end", http.StatusFound)
		case "/redirect-end":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<html><body>redirected</body></html>"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	tests := []struct {
		name     string
		url      string
		wantBody string
		wantURL  string
		wantErr  bool
	}{
		{
			name:     "successful fetch",
			url:      ts.URL + "/ok",
			wantBody: "<html><body>hello</body></html>",
			wantURL:  ts.URL + "/ok",
		},
		{
			name:     "redirect following",
			url:      ts.URL + "/redirect-start",
			wantBody: "<html><body>redirected</body></html>",
			wantURL:  ts.URL + "/redirect-end",
		},
		{
			name:    "bad url",
			url:     "http://\x00invalid",
			wantErr: true,
		},
		{
			name:    "connection refused",
			url:     "http://127.0.0.1:1",
			wantErr: true,
		},
	}

	retriever := &HTTPRetriever{Timeout: 5 * time.Second}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := retriever.Retrieve(context.Background(), tt.url)
			if tt.wantErr {
				require.Error(t, err)
				assert.Nil(t, result)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantBody, string(result.Body))
			assert.Equal(t, tt.wantURL, result.URL)
			assert.NotNil(t, result.Header)
		})
	}
}

func TestHTTPRetriever_TargetStatus(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
			_, _ = w.Write([]byte("<html><body>fine</body></html>"))
		case "/moved":
			http.Redirect(w, r, "/gone", http.StatusMovedPermanently)
		case "/gone":
			http.NotFound(w, r)
		case "/removed":
			w.WriteHeader(http.StatusGone)
			_, _ = w.Write([]byte("<html><head><title>410 Gone</title></head></html>"))
		case "/broken":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("<html><head><title>oops</title></head></html>"))
		case "/origin-error":
			w.WriteHeader(520) // no standard status text
		}
	}))
	defer ts.Close()

	tests := []struct {
		name       string
		path       string
		wantURL    string // URL in the error, empty when no error is expected
		wantCode   int
		wantStatus string
	}{
		{name: "200 is extracted", path: "/ok"},
		{name: "404", path: "/gone", wantURL: "/gone", wantCode: 404, wantStatus: "404 Not Found"},
		{name: "410", path: "/removed", wantURL: "/removed", wantCode: 410, wantStatus: "410 Gone"},
		{name: "500", path: "/broken", wantURL: "/broken", wantCode: 500, wantStatus: "500 Internal Server Error"},
		{name: "redirect to 404 reports the final url", path: "/moved", wantURL: "/gone", wantCode: 404, wantStatus: "404 Not Found"},
		{name: "unknown code", path: "/origin-error", wantURL: "/origin-error", wantCode: 520, wantStatus: "520"},
	}

	retriever := &HTTPRetriever{Timeout: 5 * time.Second}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := retriever.Retrieve(context.Background(), ts.URL+tt.path)
			if tt.wantCode == 0 {
				require.NoError(t, err)
				assert.Equal(t, "<html><body>fine</body></html>", string(result.Body))
				return
			}
			require.Error(t, err)
			assert.Nil(t, result)
			statusErr, ok := errors.AsType[*TargetStatusError](err)
			require.True(t, ok, "want *TargetStatusError, got %T: %v", err, err)
			assert.Equal(t, TargetStatusError{URL: ts.URL + tt.wantURL, Code: tt.wantCode, Status: tt.wantStatus}, *statusErr)
			assert.Equal(t, ts.URL+tt.wantURL+" returned "+tt.wantStatus, err.Error())
		})
	}
}

func TestHTTPRetriever_BinaryContent(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ct := r.URL.Query().Get("ct"); ct != "" {
			w.Header().Set("Content-Type", ct)
		}
		if r.URL.Path == "/moved" {
			http.Redirect(w, r, "/doc.pdf?ct=application/pdf", http.StatusFound)
			return
		}
		_, _ = w.Write([]byte("<html><body>page</body></html>"))
	}))
	defer ts.Close()

	tests := []struct {
		name       string
		path       string
		wantBinary bool
	}{
		{name: "png", path: "/a?ct=image/png", wantBinary: true},
		{name: "svg", path: "/a?ct=image/svg%2Bxml", wantBinary: true},
		{name: "pdf with parameters, mixed case", path: "/a?ct=Application/PDF%3B%20name=x.pdf", wantBinary: true},
		{name: "octet-stream", path: "/a?ct=application/octet-stream", wantBinary: true},
		{name: "malformed parameters", path: "/a?ct=image/jpeg%3B%3B", wantBinary: true},
		{name: "image with trailing junk", path: "/a?ct=image/jpeg%20foo", wantBinary: true},
		{name: "two merged pdf values", path: "/a?ct=application/pdf,%20application/pdf", wantBinary: true},
		{name: "octet-stream with trailing junk", path: "/a?ct=application/octet-stream%20foo", wantBinary: true},
		{name: "malformed html header", path: "/a?ct=text/html%20foo"},
		{name: "redirect to a pdf", path: "/moved", wantBinary: true},
		{name: "html", path: "/a?ct=text/html%3B%20charset=utf-8"},
		{name: "plain text", path: "/a?ct=text/plain"},
		{name: "xhtml", path: "/a?ct=application/xhtml%2Bxml"},
		{name: "json is not refused", path: "/a?ct=application/json"},
		{name: "sniffed type", path: "/a"},
	}

	retriever := &HTTPRetriever{Timeout: 5 * time.Second}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := retriever.Retrieve(context.Background(), ts.URL+tt.path)
			if !tt.wantBinary {
				require.NoError(t, err)
				assert.Contains(t, string(result.Body), "page")
				return
			}
			require.ErrorIs(t, err, ErrBinaryContent)
			assert.Nil(t, result)
		})
	}
}

func TestExtractTargetStatus(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte("<html><head><title>404 Not Found</title></head><body><h1>404 Not Found</h1></body></html>"))
	}))
	defer ts.Close()

	lr := UReadability{TimeOut: 5 * time.Second, SnippetSize: 200}
	res, err := lr.Extract(context.Background(), ts.URL+"/dead")
	assert.Nil(t, res, "a dead page must not be extracted as an article")
	statusErr, ok := errors.AsType[*TargetStatusError](err)
	require.True(t, ok, "want *TargetStatusError, got %T: %v", err, err)
	assert.Equal(t, http.StatusNotFound, statusErr.Code)
}

func TestHTTPRetriever_UserAgent(t *testing.T) {
	var receivedUA string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedUA = r.Header.Get("User-Agent")
		_, _ = w.Write([]byte("ok"))
	}))
	defer ts.Close()

	retriever := &HTTPRetriever{Timeout: 5 * time.Second}
	_, err := retriever.Retrieve(context.Background(), ts.URL)
	require.NoError(t, err)
	assert.Equal(t, userAgent, receivedUA)
}

func TestHTTPRetriever_ResponseHeaders(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=windows-1251")
		w.Header().Set("X-Custom", "test-value")
		_, _ = w.Write([]byte("ok"))
	}))
	defer ts.Close()

	retriever := &HTTPRetriever{Timeout: 5 * time.Second}
	result, err := retriever.Retrieve(context.Background(), ts.URL)
	require.NoError(t, err)
	assert.Equal(t, "text/html; charset=windows-1251", result.Header.Get("Content-Type"))
	assert.Equal(t, "test-value", result.Header.Get("X-Custom"))
}

func TestCloudflareRetriever_Retrieve(t *testing.T) {
	const testHTML = "<html><body>rendered content</body></html>"

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// verify request method and path
		assert.Equal(t, "POST", r.Method)
		assert.Equal(t, "/accounts/test-account/browser-rendering/content", r.URL.Path)
		assert.Equal(t, "Bearer test-token", r.Header.Get("Authorization"))
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))

		// verify request body
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		var req cfRequest
		require.NoError(t, json.Unmarshal(body, &req))
		assert.Equal(t, "networkidle0", req.GotoOptions.WaitUntil)

		switch req.URL {
		case "https://example.com/json-response":
			w.Header().Set("Content-Type", "application/json")
			resp := cfResponse{Success: true, Result: testHTML}
			_ = json.NewEncoder(w).Encode(resp)
		case "https://example.com/raw-html":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(testHTML))
		case "https://example.com/error":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"success":false,"errors":[{"message":"forbidden"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	tests := []struct {
		name     string
		url      string
		wantBody string
		wantURL  string
		wantErr  string
	}{
		{
			name:     "successful fetch with JSON response",
			url:      "https://example.com/json-response",
			wantBody: testHTML,
			wantURL:  "https://example.com/json-response",
		},
		{
			name:     "successful fetch with raw HTML response",
			url:      "https://example.com/raw-html",
			wantBody: testHTML,
			wantURL:  "https://example.com/raw-html",
		},
		{
			name:    "API error returns error",
			url:     "https://example.com/error",
			wantErr: "cloudflare API error: status 403",
		},
	}

	retriever := &CloudflareRetriever{
		AccountID: "test-account",
		APIToken:  "test-token",
		BaseURL:   ts.URL,
		Timeout:   5 * time.Second,
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := retriever.Retrieve(context.Background(), tt.url)
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				assert.Nil(t, result)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantBody, string(result.Body))
			assert.Equal(t, tt.wantURL, result.URL)
			assert.Equal(t, "text/html; charset=utf-8", result.Header.Get("Content-Type"))
		})
	}
}

func TestCloudflareRetriever_TargetStatus(t *testing.T) {
	const testHTML = "<html><body>rendered content</body></html>"
	var calls atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var req cfRequest
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		w.Header().Set("Content-Type", "application/json")
		switch req.URL {
		case "https://example.com/ok":
			_, _ = fmt.Fprintf(w, `{"success":true,"result":%q,"meta":{"status":200,"finalUrl":"https://example.com/ok"}}`, testHTML)
		case "https://example.com/short":
			_, _ = fmt.Fprintf(w, `{"success":true,"result":%q,"meta":{"status":200,"finalUrl":"https://example.com/long/page"}}`, testHTML)
		case "https://example.com/blank":
			_, _ = fmt.Fprintf(w, `{"success":true,"result":%q,"meta":{"status":200,"finalUrl":"about:blank"}}`, testHTML)
		case "https://example.com/no-meta":
			_, _ = fmt.Fprintf(w, `{"success":true,"result":%q}`, testHTML)
		case "https://example.com/moved":
			_, _ = fmt.Fprintf(w, `{"success":true,"result":"<html><title>404</title></html>","meta":{"status":404,"finalUrl":"https://example.com/gone"}}`)
		case "https://example.com/empty":
			_, _ = fmt.Fprintf(w, `{"success":true,"result":"","meta":{"status":410}}`)
		case "https://example.com/float":
			_, _ = fmt.Fprintf(w, `{"success":true,"result":"<html></html>","meta":{"status":404.0}}`)
		case "https://example.com/busy":
			// the target's own 429, not Cloudflare's rate limit, so it is not retried
			_, _ = fmt.Fprintf(w, `{"success":true,"result":"<html></html>","meta":{"status":429}}`)
		}
	}))
	defer ts.Close()

	tests := []struct {
		name       string
		url        string
		wantURL    string // URL in the error, or of the result when no error is expected
		wantCode   int
		wantStatus string
	}{
		{name: "200 is returned", url: "https://example.com/ok", wantURL: "https://example.com/ok"},
		{name: "no meta is returned as before", url: "https://example.com/no-meta", wantURL: "https://example.com/no-meta"},
		{name: "a redirect gives the final url", url: "https://example.com/short", wantURL: "https://example.com/long/page"},
		{name: "a final url that is not a web address is ignored", url: "https://example.com/blank", wantURL: "https://example.com/blank"},
		{name: "404 after redirect reports the final url", url: "https://example.com/moved",
			wantURL: "https://example.com/gone", wantCode: 404, wantStatus: "404 Not Found"},
		{name: "410 with empty result and no final url", url: "https://example.com/empty",
			wantURL: "https://example.com/empty", wantCode: 410, wantStatus: "410 Gone"},
		{name: "status sent as a float", url: "https://example.com/float",
			wantURL: "https://example.com/float", wantCode: 404, wantStatus: "404 Not Found"},
		{name: "target 429 is not retried", url: "https://example.com/busy",
			wantURL: "https://example.com/busy", wantCode: 429, wantStatus: "429 Too Many Requests"},
	}

	retriever := &CloudflareRetriever{AccountID: "a", APIToken: "t", BaseURL: ts.URL, Timeout: 5 * time.Second,
		MaxRetries: 2, RetryDelay: time.Millisecond}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls.Store(0)
			result, err := retriever.Retrieve(context.Background(), tt.url)
			assert.Equal(t, int32(1), calls.Load(), "one request to cloudflare")
			if tt.wantCode == 0 {
				require.NoError(t, err)
				assert.Equal(t, testHTML, string(result.Body))
				assert.Equal(t, tt.wantURL, result.URL)
				return
			}
			assert.Nil(t, result)
			statusErr, ok := errors.AsType[*TargetStatusError](err)
			require.True(t, ok, "want *TargetStatusError, got %T: %v", err, err)
			assert.Equal(t, TargetStatusError{URL: tt.wantURL, Code: tt.wantCode, Status: tt.wantStatus}, *statusErr)
		})
	}
}

func TestCloudflareRetriever_URLPathConstruction(t *testing.T) {
	// verify that the retriever constructs the correct Cloudflare API URL path from AccountID
	var capturedPath string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedPath = r.URL.Path
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte("forbidden"))
	}))
	defer ts.Close()

	retriever := &CloudflareRetriever{
		AccountID: "my-account",
		APIToken:  "my-token",
		BaseURL:   ts.URL,
		Timeout:   5 * time.Second,
	}
	_, err := retriever.Retrieve(context.Background(), "https://example.com")
	require.Error(t, err)
	assert.Equal(t, "/accounts/my-account/browser-rendering/content", capturedPath)
}

func TestCloudflareRetriever_WaitUntil(t *testing.T) {
	var got []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req cfRequest
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		got = append(got, req.GotoOptions.WaitUntil)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(cfResponse{Success: true, Result: "<html></html>"})
	}))
	defer ts.Close()

	retriever := &CloudflareRetriever{AccountID: "a", APIToken: "t", BaseURL: ts.URL, Timeout: 5 * time.Second}
	for _, u := range []string{"https://example.com/page", "https://www.reddit.com/r/x/comments/1/t/", "https://redd.it/1"} {
		_, err := retriever.Retrieve(context.Background(), u)
		require.NoError(t, err)
	}
	assert.Equal(t, []string{"networkidle0", "networkidle2", "networkidle2"}, got, "Reddit pages stop waiting at networkidle2")
}

func TestCloudflareRetriever_SuccessEmptyResult(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true,"result":""}`))
	}))
	defer ts.Close()

	retriever := &CloudflareRetriever{
		AccountID: "test-account",
		APIToken:  "test-token",
		BaseURL:   ts.URL,
		Timeout:   5 * time.Second,
	}
	_, err := retriever.Retrieve(context.Background(), "https://example.com")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "empty content")
}

func TestCloudflareRetriever_SuccessFalse(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":false,"errors":[{"message":"rate limited"}]}`))
	}))
	defer ts.Close()

	retriever := &CloudflareRetriever{
		AccountID: "test-account",
		APIToken:  "test-token",
		BaseURL:   ts.URL,
		Timeout:   5 * time.Second,
	}
	_, err := retriever.Retrieve(context.Background(), "https://example.com")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "success=false")
}

func TestCloudflareRetriever_RateLimitThenSuccess(t *testing.T) {
	const testHTML = "<html><body>recovered</body></html>"
	var calls atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if n < 3 {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"success":false,"errors":[{"code":2001,"message":"Rate limit exceeded"}]}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(cfResponse{Success: true, Result: testHTML})
	}))
	defer ts.Close()

	retriever := &CloudflareRetriever{
		AccountID:  "test-account",
		APIToken:   "test-token",
		BaseURL:    ts.URL,
		Timeout:    5 * time.Second,
		MaxRetries: 3,
		RetryDelay: 10 * time.Millisecond, // fast in tests
	}
	result, err := retriever.Retrieve(context.Background(), "https://example.com")
	require.NoError(t, err)
	assert.Equal(t, testHTML, string(result.Body))
	assert.Equal(t, int32(3), calls.Load(), "should have retried twice before succeeding")
}

func TestCloudflareRetriever_RateLimitExhausted(t *testing.T) {
	var calls atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"success":false,"errors":[{"code":2001,"message":"Rate limit exceeded"}]}`))
	}))
	defer ts.Close()

	retriever := &CloudflareRetriever{
		AccountID:  "test-account",
		APIToken:   "test-token",
		BaseURL:    ts.URL,
		Timeout:    5 * time.Second,
		MaxRetries: 2,
		RetryDelay: 10 * time.Millisecond,
	}
	_, err := retriever.Retrieve(context.Background(), "https://example.com")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "429")
	assert.Equal(t, int32(3), calls.Load(), "initial attempt + 2 retries")
}

func TestCloudflareRetriever_NavigatedThenSuccess(t *testing.T) {
	const navigated = `{"success":false,"errors":[{"code":6000,"message":"The execution context was destroyed, most likely because of a navigation or page reload."}]}`
	tests := []struct {
		name      string
		status    int
		body      string
		wantCalls int32
		wantErr   bool
	}{
		{name: "navigation is retried", status: http.StatusUnprocessableEntity, body: navigated, wantCalls: 2},
		{name: "another 422 is not", status: http.StatusUnprocessableEntity,
			body: `{"success":false,"errors":[{"code":6002,"message":"A timeout was reached."}]}`, wantCalls: 1, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int32
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if calls.Add(1) == 1 {
					w.WriteHeader(tt.status)
					_, _ = w.Write([]byte(tt.body))
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(cfResponse{Success: true, Result: "<html><body>rendered</body></html>"})
			}))
			defer ts.Close()

			retriever := &CloudflareRetriever{AccountID: "test-account", APIToken: "test-token", BaseURL: ts.URL,
				Timeout: 5 * time.Second, MaxRetries: 2, RetryDelay: 10 * time.Millisecond}
			result, err := retriever.Retrieve(context.Background(), "https://example.com")
			assert.Equal(t, tt.wantCalls, calls.Load())
			if tt.wantErr {
				require.Error(t, err)
				assert.Contains(t, err.Error(), "422")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, "<html><body>rendered</body></html>", string(result.Body))
		})
	}
}

func TestCloudflareRetriever_RateLimitHonoursRetryAfter(t *testing.T) {
	var calls atomic.Int32
	var timestamps [3]time.Time
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if int(n) <= len(timestamps) {
			timestamps[n-1] = time.Now()
		}
		if n < 2 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`rate limited`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(cfResponse{Success: true, Result: "<html>ok</html>"})
	}))
	defer ts.Close()

	retriever := &CloudflareRetriever{
		AccountID:  "test-account",
		APIToken:   "test-token",
		BaseURL:    ts.URL,
		Timeout:    5 * time.Second,
		MaxRetries: 2,
		RetryDelay: 10 * time.Second, // would be ignored in favour of Retry-After
	}
	start := time.Now()
	_, err := retriever.Retrieve(context.Background(), "https://example.com")
	elapsed := time.Since(start)
	require.NoError(t, err)
	assert.GreaterOrEqual(t, elapsed, 900*time.Millisecond, "should have waited for Retry-After")
	assert.Less(t, elapsed, 3*time.Second, "should have used 1s Retry-After, not 10s base delay")
}

func TestCloudflareRetriever_RateLimitContextCancelled(t *testing.T) {
	var calls atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`rate limited`))
	}))
	defer ts.Close()

	retriever := &CloudflareRetriever{
		AccountID:  "test-account",
		APIToken:   "test-token",
		BaseURL:    ts.URL,
		Timeout:    5 * time.Second,
		MaxRetries: 5,
		RetryDelay: 10 * time.Second, // long enough that ctx cancel will fire first
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, err := retriever.Retrieve(ctx, "https://example.com")
	require.Error(t, err)
	assert.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Equal(t, int32(1), calls.Load(), "should abort in backoff before second call")
}

func TestCloudflareRetriever_RateLimitRetriesDisabled(t *testing.T) {
	tests := []struct {
		name       string
		maxRetries int
	}{
		{name: "zero means no retries", maxRetries: 0},
		{name: "negative clamped to zero", maxRetries: -1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int32
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`rate limited`))
			}))
			defer ts.Close()

			retriever := &CloudflareRetriever{
				AccountID:  "test-account",
				APIToken:   "test-token",
				BaseURL:    ts.URL,
				Timeout:    5 * time.Second,
				MaxRetries: tt.maxRetries,
			}
			_, err := retriever.Retrieve(context.Background(), "https://example.com")
			require.Error(t, err)
			assert.Equal(t, int32(1), calls.Load())
		})
	}
}

func TestCloudflareRetriever_Unavailable(t *testing.T) {
	answer := func(code int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(code)
			_, _ = w.Write([]byte(body))
		}
	}
	tests := []struct {
		name            string
		handler         http.HandlerFunc
		hang            bool          // Cloudflare does not answer until the case ends
		callerTimeout   time.Duration // deadline of the caller's context, none when zero
		wantUnavailable bool          // asking again later may succeed
		wantTarget      int           // status of the TargetStatusError, 0 for none
	}{
		{name: "rate limited on every attempt", handler: answer(http.StatusTooManyRequests,
			`{"success":false,"errors":[{"code":2001,"message":"Rate limit exceeded"}]}`), wantUnavailable: true},
		{name: "internal error", handler: answer(http.StatusInternalServerError, `{"success":false}`), wantUnavailable: true},
		{name: "bad gateway", handler: answer(http.StatusBadGateway, `bad gateway`), wantUnavailable: true},
		{name: "no answer in time", hang: true, wantUnavailable: true},
		{name: "answer cut short", handler: func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "100")
			_, _ = w.Write([]byte(`{"success":`))
		}, wantUnavailable: true},
		{name: "caller gone while waiting", callerTimeout: 50 * time.Millisecond, hang: true},
		{name: "token refused", handler: answer(http.StatusUnauthorized, `{"success":false}`)},
		{name: "bad request", handler: answer(http.StatusBadRequest, `{"success":false}`)},
		{name: "page Cloudflare could not render", handler: answer(http.StatusUnprocessableEntity,
			`{"success":false,"errors":[{"code":6000,"message":"net::ERR_NAME_NOT_RESOLVED"}]}`)},
		{name: "rendered page answered 404", handler: answer(http.StatusOK,
			`{"success":true,"result":"<html><body>gone</body></html>","meta":{"status":404}}`), wantTarget: 404},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handler, release := tt.handler, make(chan struct{})
			if tt.hang {
				handler = func(http.ResponseWriter, *http.Request) { <-release }
			}
			ts := httptest.NewServer(handler)
			defer ts.Close()
			defer close(release) // before ts.Close, which waits for the handler
			retriever := &CloudflareRetriever{AccountID: "test-account", APIToken: "test-token", BaseURL: ts.URL,
				Timeout: 200 * time.Millisecond, MaxRetries: 1, RetryDelay: time.Millisecond}
			if tt.callerTimeout > 0 {
				retriever.Timeout = 5 * time.Second
			}
			ctx := context.Background()
			if tt.callerTimeout > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, tt.callerTimeout)
				defer cancel()
			}

			_, err := retriever.Retrieve(ctx, "https://example.com")
			require.Error(t, err)
			assert.Equal(t, tt.wantUnavailable, errors.Is(err, ErrUnavailable), "unavailable for now: %v", err)
			var statusErr *TargetStatusError
			if tt.wantTarget == 0 {
				assert.NotErrorAs(t, err, &statusErr)
				return
			}
			require.ErrorAs(t, err, &statusErr)
			assert.Equal(t, tt.wantTarget, statusErr.Code)
		})
	}
}

func TestParseRetryAfter(t *testing.T) {
	tests := []struct {
		name  string
		value string
		want  time.Duration
		// allow a bit of slack for HTTP-date cases where time.Until is evaluated at assertion time
		tolerance time.Duration
	}{
		{name: "empty", value: "", want: 0},
		{name: "seconds", value: "5", want: 5 * time.Second},
		{name: "zero", value: "0", want: 0},
		{name: "negative", value: "-5", want: 0},
		{name: "garbage", value: "soon", want: 0},
		{name: "http date in the past", value: "Mon, 02 Jan 2006 15:04:05 GMT", want: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := parseRetryAfter(tt.value)
			if tt.tolerance == 0 {
				assert.Equal(t, tt.want, got)
				return
			}
			assert.InDelta(t, tt.want, got, float64(tt.tolerance))
		})
	}
}
