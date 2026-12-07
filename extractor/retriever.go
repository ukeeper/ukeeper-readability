package extractor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	log "github.com/go-pkgz/lgr"
)

//go:generate moq -out retriever_mock_test.go -skip-ensure -fmt goimports . Retriever

// Retriever abstracts how page content is fetched from a URL
type Retriever interface {
	Retrieve(ctx context.Context, url string) (*RetrieveResult, error)
}

// RetrieveResult holds the raw page content and metadata from a retrieval
type RetrieveResult struct {
	Body   []byte      // raw page content (HTML)
	URL    string      // final URL after redirects
	Header http.Header // response headers (for charset detection)

	// MediaPrefix, when set, goes in front of every picture and media address of the extracted article, as the
	// Wayback Machine serves its copies of a page's pictures under a prefix
	MediaPrefix string
}

// ErrUnavailable is wrapped by an error of a retriever whose service did not serve the request for now: the
// Wayback Machine or Cloudflare Browser Rendering limited the rate (429), failed on its side (5xx) or did not answer.
// asking again later may succeed
var ErrUnavailable = errors.New("unavailable for now")

// TargetStatusError is returned by a Retriever when the target page answers with a 4xx or 5xx status,
// so a dead or broken page is reported instead of being extracted as an article
type TargetStatusError struct {
	URL    string // URL that answered with the status, after redirects
	Code   int    // HTTP status code, e.g. 404
	Status string // status line built from the code, e.g. "404 Not Found"
}

// Error returns "<url> returned <status>"
func (e *TargetStatusError) Error() string {
	return fmt.Sprintf("%s returned %s", e.URL, e.Status)
}

// newTargetStatusError makes a TargetStatusError for code >= 400 and returns nil otherwise.
// the status text comes from the code, so both retrievers produce the same message whatever
// reason phrase the target sent
func newTargetStatusError(targetURL string, code int) *TargetStatusError {
	if code < http.StatusBadRequest {
		return nil
	}
	return &TargetStatusError{URL: targetURL, Code: code, Status: strings.TrimSpace(fmt.Sprintf("%d %s", code, http.StatusText(code)))}
}

// ErrBinaryContent is returned, wrapped, by HTTPRetriever when the target answers with an image, a PDF or
// application/octet-stream, which have no article to extract
var ErrBinaryContent = errors.New("binary content")

// isBinaryContentType reports whether a Content-Type header names an image, a PDF or application/octet-stream.
// other types pass, since many servers label text pages wrongly
func isBinaryContentType(value string) bool {
	mt, _, err := mime.ParseMediaType(value)
	if err != nil { // the media type alone, up to junk such as a second merged value: "application/pdf, application/pdf"
		mt = strings.ToLower(strings.TrimSpace(value))
		if i := strings.IndexAny(mt, ";, \t"); i >= 0 {
			mt = mt[:i]
		}
	}
	return strings.HasPrefix(mt, "image/") || mt == "application/pdf" || mt == "application/octet-stream"
}

// HTTPRetriever fetches pages using a standard HTTP client
type HTTPRetriever struct {
	Timeout time.Duration

	once   sync.Once
	client *http.Client
}

const httpDefaultTimeout = 30 * time.Second

func (h *HTTPRetriever) httpClient() *http.Client {
	h.once.Do(func() {
		timeout := h.Timeout
		if timeout == 0 {
			timeout = httpDefaultTimeout
		}
		h.client = &http.Client{Timeout: timeout}
	})
	return h.client
}

// Retrieve fetches the URL using an HTTP GET with Safari user-agent, following redirects.
// a 4xx or 5xx answer from the final URL is returned as *TargetStatusError, and an image, PDF or
// application/octet-stream answer as an error wrapping ErrBinaryContent, both without reading the body
func (h *HTTPRetriever) Retrieve(ctx context.Context, reqURL string) (*RetrieveResult, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", reqURL, http.NoBody)
	if err != nil {
		log.Printf("[WARN] failed to create request for %s, error=%v", reqURL, err)
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := h.httpClient().Do(req)
	if err != nil {
		log.Printf("[WARN] failed to get anything from %s, error=%v", reqURL, err)
		return nil, err
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			log.Printf("[WARN] failed to close response body, error=%v", closeErr)
		}
	}()

	if statusErr := newTargetStatusError(resp.Request.URL.String(), resp.StatusCode); statusErr != nil {
		log.Printf("[WARN] %v", statusErr)
		return nil, statusErr
	}

	if ct := resp.Header.Get("Content-Type"); isBinaryContentType(ct) {
		err = fmt.Errorf("%w: %s is %s", ErrBinaryContent, resp.Request.URL.String(), ct)
		log.Printf("[WARN] %v", err)
		return nil, err
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		log.Printf("[WARN] failed to read data from %s, error=%v", reqURL, err)
		return nil, err
	}

	return &RetrieveResult{
		Body:   body,
		URL:    resp.Request.URL.String(),
		Header: resp.Header,
	}, nil
}

const (
	cfDefaultBaseURL   = "https://api.cloudflare.com/client/v4"
	cfDefaultWaitUntil = "networkidle0"
	// Reddit keeps connections open, so networkidle0 waits out the whole timeout there, while an earlier point
	// such as load ends in Reddit's own navigation; networkidle2 comes after the post and comments are rendered
	cfRedditWaitUntil   = "networkidle2"
	cfDefaultTimeout    = 60 * time.Second
	cfDefaultRetryDelay = 11 * time.Second // free tier: 1 req / 10s — add a little headroom
	cfMaxRetryDelay     = 30 * time.Second

	// CFDefaultMaxRetries is the suggested MaxRetries value for production CloudflareRetriever setup.
	// 2 retries keeps worst-case backoff at ~33s (11s + 22s) so the total handler time stays under
	// common upstream timeouts (nginx proxy_read_timeout default is 60s). Callers must set MaxRetries
	// explicitly — CloudflareRetriever does not substitute a default for the zero value.
	CFDefaultMaxRetries = 2
)

// errCFRateLimited is wrapped, with ErrUnavailable, by the error of the single-attempt inner retrieve when the
// CF API signals rate limiting; the outer Retrieve uses it to decide whether to back off and retry.
var errCFRateLimited = errors.New("rate limited")

// errCFNavigated is returned by the single-attempt inner retrieve when the page navigated while Cloudflare's
// browser was rendering it (status 422, "execution context was destroyed"), as pages that redirect or rewrite
// their address from a script do; another attempt usually gets the page
var errCFNavigated = errors.New("page navigated during rendering")

// CloudflareRetriever fetches pages using Cloudflare Browser Rendering API.
// it sends a POST to the /content endpoint which returns fully rendered HTML after JS execution.
// on HTTP 429 it retries with backoff (respecting Retry-After) up to MaxRetries times. an error wraps
// ErrUnavailable when Cloudflare limited the rate on the last attempt, failed on its side (5xx) or did not answer.
type CloudflareRetriever struct {
	AccountID  string
	APIToken   string
	BaseURL    string        // override for testing; defaults to Cloudflare API
	Timeout    time.Duration // per-request HTTP client timeout; defaults to 60s
	MaxRetries int           // number of retries on 429; 0 means no retries. use CFDefaultMaxRetries (2) for sensible production default
	RetryDelay time.Duration // base delay between 429 retries; defaults to 11s (CF free tier is 1 req/10s)

	once   sync.Once
	client *http.Client
}

func (c *CloudflareRetriever) httpClient() *http.Client {
	c.once.Do(func() {
		timeout := c.Timeout
		if timeout == 0 {
			timeout = cfDefaultTimeout
		}
		c.client = &http.Client{Timeout: timeout}
	})
	return c.client
}

type cfRequest struct {
	URL         string        `json:"url"`
	GotoOptions cfGotoOptions `json:"gotoOptions"`
}

type cfGotoOptions struct {
	WaitUntil string `json:"waitUntil"`
}

type cfResponse struct {
	Success bool    `json:"success"`
	Result  string  `json:"result"`
	Meta    *cfMeta `json:"meta,omitempty"`
}

// cfMeta is the optional page metadata of a /content response
type cfMeta struct {
	Status   float64 `json:"status"`   // HTTP status returned by the target page; a JSON number in the API schema
	FinalURL string  `json:"finalUrl"` // URL that served the page after redirects
}

// Retrieve fetches the URL via Cloudflare Browser Rendering /content endpoint.
// on HTTP 429, or when the page navigated during rendering, it backs off and retries up to MaxRetries times, holding the caller's
// connection open in the meantime. aborts early if the caller's context is canceled.
// MaxRetries: 0 means no retries. RetryDelay: 0 falls back to the package default.
func (c *CloudflareRetriever) Retrieve(ctx context.Context, reqURL string) (*RetrieveResult, error) {
	maxRetries := max(c.MaxRetries, 0)
	baseDelay := c.RetryDelay
	if baseDelay <= 0 {
		baseDelay = cfDefaultRetryDelay
	}

	var lastErr error
	for attempt := 0; attempt <= maxRetries; attempt++ {
		result, retryAfter, err := c.doRetrieve(ctx, reqURL)
		if err == nil {
			return result, nil
		}
		lastErr = err
		if !errors.Is(err, errCFRateLimited) && !errors.Is(err, errCFNavigated) {
			return nil, err
		}
		if attempt == maxRetries {
			break
		}
		delay := retryAfter
		if delay <= 0 {
			delay = baseDelay << attempt // 11s, 22s, 44s, ...
		}
		if delay > cfMaxRetryDelay {
			delay = cfMaxRetryDelay
		}
		log.Printf("[INFO] %v for %s, retry %d/%d after %s", err, reqURL, attempt+1, maxRetries, delay)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(delay):
		}
	}
	return nil, lastErr
}

// doRetrieve performs a single Browser Rendering request. on 429 it returns an error wrapping ErrUnavailable and
// errCFRateLimited, and the parsed Retry-After duration (0 if absent or unparseable); a 5xx, no answer or an answer
// that stops part way wraps ErrUnavailable, unless the caller's context ended
func (c *CloudflareRetriever) doRetrieve(ctx context.Context, reqURL string) (*RetrieveResult, time.Duration, error) {
	baseURL := c.BaseURL
	if baseURL == "" {
		baseURL = cfDefaultBaseURL
	}
	endpoint := fmt.Sprintf("%s/accounts/%s/browser-rendering/content", baseURL, c.AccountID)

	waitUntil := cfDefaultWaitUntil
	if isRedditURL(reqURL) {
		waitUntil = cfRedditWaitUntil
	}
	cfReq := cfRequest{
		URL:         reqURL,
		GotoOptions: cfGotoOptions{WaitUntil: waitUntil},
	}
	reqBody, err := json.Marshal(cfReq)
	if err != nil {
		return nil, 0, fmt.Errorf("marshal cf request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, "POST", endpoint, bytes.NewReader(reqBody))
	if err != nil {
		return nil, 0, fmt.Errorf("create cf request: %w", err)
	}
	httpReq.Header.Set("Authorization", "Bearer "+c.APIToken)
	httpReq.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient().Do(httpReq)
	if err != nil {
		log.Printf("[WARN] cloudflare request failed for %s, error=%v", reqURL, err)
		return nil, 0, cfUnavailable(ctx, err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			log.Printf("[WARN] failed to close cf response body, error=%v", closeErr)
		}
	}()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		log.Printf("[WARN] failed to read cf response for %s, error=%v", reqURL, err)
		return nil, 0, cfUnavailable(ctx, err)
	}

	if resp.StatusCode == http.StatusTooManyRequests {
		retryAfter := parseRetryAfter(resp.Header.Get("Retry-After"))
		return nil, retryAfter, fmt.Errorf("cloudflare: %w: %w: status 429", ErrUnavailable, errCFRateLimited)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, 0, cfStatusError(resp.StatusCode, body)
	}

	finalURL := reqURL
	// try JSON response format first: {"success": true, "result": "<html>"}
	var cfResp cfResponse
	if err = json.Unmarshal(body, &cfResp); err == nil {
		if cfResp.Meta != nil {
			targetURL := cfResp.Meta.FinalURL
			if targetURL == "" {
				targetURL = reqURL
			}
			// the target's own status, never retried: errCFRateLimited covers only Cloudflare's 429
			if statusErr := newTargetStatusError(targetURL, int(cfResp.Meta.Status)); statusErr != nil {
				log.Printf("[WARN] cloudflare: %v", statusErr)
				return nil, 0, statusErr
			}
		}
		if cfResp.Meta != nil && isWebURL(cfResp.Meta.FinalURL) {
			finalURL = cfResp.Meta.FinalURL
		}
		switch {
		case cfResp.Success && cfResp.Result != "":
			body = []byte(cfResp.Result)
		case cfResp.Success && cfResp.Result == "":
			return nil, 0, fmt.Errorf("cloudflare returned empty content for %s", reqURL)
		default: // !cfResp.Success
			return nil, 0, fmt.Errorf("cloudflare API returned success=false for %s", reqURL)
		}
	}
	// if unmarshal fails, use the raw body as-is (raw HTML response)

	header := make(http.Header)
	header.Set("Content-Type", "text/html; charset=utf-8")

	// URL is the final URL after redirects when Cloudflare reports one, as the HTTP retriever gives it, else the
	// requested one
	return &RetrieveResult{
		Body:   body,
		URL:    finalURL,
		Header: header,
	}, 0, nil
}

// cfStatusError is the error of a Cloudflare answer with status code other than 200 and 429: errCFNavigated when
// the page navigated while it was rendered, ErrUnavailable for a 5xx, and an API error naming the status otherwise
func cfStatusError(code int, body []byte) error {
	if code == http.StatusUnprocessableEntity && bytes.Contains(bytes.ToLower(body), []byte("execution context was destroyed")) {
		return fmt.Errorf("cloudflare: %w", errCFNavigated)
	}
	if len(body) > 512 {
		body = body[:512]
	}
	if code >= http.StatusInternalServerError {
		return fmt.Errorf("cloudflare: %w: status %d, body: %s", ErrUnavailable, code, string(body))
	}
	return fmt.Errorf("cloudflare API error: status %d, body: %s", code, string(body))
}

// cfUnavailable marks err, a request to Cloudflare that got no answer or one cut short, as ErrUnavailable, so the
// caller asks again later; when the caller's own context ended, err is returned as it is, since nobody waits for it.
// a page that never settles within Timeout also ends here, since Cloudflare's own navigation timeout is as long;
// asking again costs a caller with capped retries a few more renders, while a refusal would end on a busy Cloudflare
func cfUnavailable(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return err
	}
	return fmt.Errorf("cloudflare: %w: %w", ErrUnavailable, err)
}

// parseRetryAfter parses an HTTP Retry-After header value as either delta-seconds
// or an HTTP date. returns 0 if empty or unparseable.
func parseRetryAfter(value string) time.Duration {
	if value == "" {
		return 0
	}
	if secs, err := strconv.Atoi(value); err == nil && secs >= 0 {
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(value); err == nil {
		if delta := time.Until(t); delta > 0 {
			return delta
		}
	}
	return 0
}
