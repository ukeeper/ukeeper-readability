package extractor

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/PuerkitoBio/goquery"
	log "github.com/go-pkgz/lgr"
)

// ErrArchive is wrapped by every error ArchiveRetriever returns, so a caller can tell a Wayback Machine failure
// from a failure of the page itself
var ErrArchive = errors.New("wayback machine")

// ErrNoArchivedCopy is returned, wrapped, by ArchiveRetriever when the Wayback Machine holds no copy of the page
// that answered 200
var ErrNoArchivedCopy = errors.New("no archived copy")

// ErrArchiveUnavailable is returned, wrapped, by ArchiveRetriever when the Wayback Machine did not serve the request
// for now: it limited the rate (429), failed on its side (5xx) or did not answer. asking again later may succeed
var ErrArchiveUnavailable = errors.New("unavailable for now")

const archiveDefaultBaseURL = "https://web.archive.org"

// ArchiveRetriever fetches the newest copy of a page the Wayback Machine took while the page answered 200, for sites
// that refuse both server addresses and Cloudflare's browser. the copy is the page as archived, without the
// Wayback Machine's toolbar or rewritten links, so its relative links resolve against the page's own URL; the
// result's MediaPrefix leads to the archive's copies of its pictures
type ArchiveRetriever struct {
	BaseURL string        // override for testing; defaults to https://web.archive.org
	Timeout time.Duration // per-request HTTP client timeout; defaults to 30s

	once   sync.Once
	client *http.Client
}

func (a *ArchiveRetriever) httpClient() *http.Client {
	a.once.Do(func() {
		timeout := a.Timeout
		if timeout == 0 {
			timeout = httpDefaultTimeout
		}
		a.client = &http.Client{Timeout: timeout}
	})
	return a.client
}

// Retrieve looks up the newest copy of reqURL that answered 200 and fetches it; when there is none and reqURL holds
// tracking parameters, such as ?ref=rss or utm_source, the copy of the address without them is used. the result's
// URL is reqURL, so the article keeps the page's own address. every error wraps ErrArchive; no copy also wraps
// ErrNoArchivedCopy, and a copy that is an image, a PDF or application/octet-stream wraps ErrBinaryContent
func (a *ArchiveRetriever) Retrieve(ctx context.Context, reqURL string) (*RetrieveResult, error) {
	base := a.BaseURL
	if base == "" {
		base = archiveDefaultBaseURL
	}
	archived := reqURL
	ts, err := a.newestCopy(ctx, base, reqURL)
	if bare := withoutTracking(reqURL); errors.Is(err, ErrNoArchivedCopy) && bare != reqURL {
		if bareTS, bareErr := a.newestCopy(ctx, base, bare); !errors.Is(bareErr, ErrNoArchivedCopy) {
			ts, err, archived = bareTS, bareErr, bare
		}
	}
	if err != nil {
		return nil, err
	}

	body, header, err := a.get(ctx, base+"/web/"+ts+"id_/"+archived)
	if err != nil {
		return nil, fmt.Errorf("%w: copy %s of %s: %w", ErrArchive, ts, archived, err)
	}
	log.Printf("[INFO] using the Wayback Machine copy %s of %s", ts, archived)
	return &RetrieveResult{Body: body, URL: reqURL, Header: header, MediaPrefix: base + "/web/" + ts + "im_/"}, nil
}

// newestCopy returns the timestamp of the newest copy of pageURL that answered 200
func (a *ArchiveRetriever) newestCopy(ctx context.Context, base, pageURL string) (string, error) {
	q := url.Values{"url": {pageURL}, "limit": {"-1"}, "filter": {"statuscode:200"}, "fl": {"timestamp"}}
	index, _, err := a.get(ctx, base+"/cdx/search/cdx?"+q.Encode())
	if err != nil {
		return "", fmt.Errorf("%w: index for %s: %w", ErrArchive, pageURL, err)
	}
	ts := strings.TrimSpace(string(index))
	if ts == "" {
		return "", fmt.Errorf("%w: %w of %s", ErrArchive, ErrNoArchivedCopy, pageURL)
	}
	if strings.ContainsAny(ts, " \n/") { // one timestamp of digits is expected; anything else is not an index answer
		return "", fmt.Errorf("%w: index for %s: unexpected answer %.100q", ErrArchive, pageURL, ts)
	}
	return ts, nil
}

// trackingParams are query parameters that mark where a link was shared from, not which page it names. Medium's
// sk is not one of them: it is a friend link's key, and the page without it is the paywalled preview
var trackingParams = map[string]bool{"ref": true, "ref_src": true, "source": true, "fbclid": true, "gclid": true,
	"igshid": true, "mc_cid": true, "mc_eid": true}

// withoutTracking returns pageURL without its tracking parameters (trackingParams and any utm_ one), the rest of
// the address as it was written, or pageURL unchanged when it holds none
func withoutTracking(pageURL string) string {
	addr, fragment, hasFragment := strings.Cut(pageURL, "#") // a fragment may hold a ?, which is not a query
	head, query, ok := strings.Cut(addr, "?")
	if !ok {
		return pageURL
	}
	var kept []string
	removed := false
	for pair := range strings.SplitSeq(query, "&") {
		key, _, _ := strings.Cut(pair, "=")
		name, err := url.QueryUnescape(key)
		if name = strings.ToLower(name); err == nil && (trackingParams[name] || strings.HasPrefix(name, "utm_")) {
			removed = true
			continue
		}
		kept = append(kept, pair)
	}
	if !removed {
		return pageURL
	}
	out := head
	if len(kept) > 0 {
		out += "?" + strings.Join(kept, "&")
	}
	if hasFragment {
		out += "#" + fragment
	}
	return out
}

// get fetches u and returns its body, decompressed when the archive serves the stored gzip bytes as they are.
// an answer other than 200 is an error naming its status, wrapping ErrArchiveUnavailable for 429 and 5xx as for
// no answer or an answer that stops part way, and an image, PDF or application/octet-stream answer
// is an error wrapping ErrBinaryContent, before its body is read
func (a *ArchiveRetriever) get(ctx context.Context, u string) ([]byte, http.Header, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, http.NoBody)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := a.httpClient().Do(req)
	if err != nil {
		if resp != nil { // the redirect policy stopped a chain of redirects, which asking again repeats
			_ = resp.Body.Close()
			return nil, nil, err
		}
		return nil, nil, fmt.Errorf("%w: %w", ErrArchiveUnavailable, err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			log.Printf("[WARN] failed to close wayback response body, error=%v", closeErr)
		}
	}()
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= http.StatusInternalServerError {
		return nil, nil, fmt.Errorf("%w: status %d", ErrArchiveUnavailable, resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, nil, fmt.Errorf("status %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); isBinaryContentType(ct) {
		return nil, nil, fmt.Errorf("%w: %s", ErrBinaryContent, ct)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		if corruptGzip(err) { // the copy itself is broken, which asking again repeats
			return nil, nil, fmt.Errorf("corrupt copy: %w", err)
		}
		// the answer stopped part way, as when the client's timeout passes while it is read
		return nil, nil, fmt.Errorf("%w: %w", ErrArchiveUnavailable, err)
	}
	if bytes.HasPrefix(body, []byte{0x1f, 0x8b}) {
		zr, zerr := gzip.NewReader(bytes.NewReader(body))
		if zerr != nil {
			return nil, nil, fmt.Errorf("gzip: %w", zerr)
		}
		if body, err = io.ReadAll(zr); err != nil {
			return nil, nil, fmt.Errorf("corrupt copy: %w", err)
		}
	}
	return body, resp.Header, nil
}

// corruptGzip reports whether err is the transport's decoding of a gzip-encoded answer failing on broken data
func corruptGzip(err error) bool {
	var corrupt flate.CorruptInputError
	return errors.Is(err, gzip.ErrChecksum) || errors.Is(err, gzip.ErrHeader) || errors.As(err, &corrupt)
}

// prefixMediaURL puts prefix in front of an http or https address, such as a picture's, and leaves anything else,
// such as a data: URI or an address already under the prefix, as it is
func prefixMediaURL(addr, prefix string) string {
	if !isWebURL(addr) || strings.HasPrefix(addr, prefix) {
		return addr
	}
	return prefix + addr
}

// prefixMedia puts prefix in front of the addresses of the pictures, video posters and media sources of the article
// html rich, srcset candidates included, after resolving them against base; links stay as they are. rich that does
// not parse is returned unchanged
func prefixMedia(rich string, base *url.URL, prefix string) string {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(rich))
	if err != nil {
		return rich
	}
	media := func(addr string) string {
		u, perr := base.Parse(strings.TrimSpace(addr))
		if perr != nil {
			return addr
		}
		return prefixMediaURL(u.String(), prefix)
	}
	changed := false
	doc.Find("img, source, video, audio").Each(func(_ int, s *goquery.Selection) {
		for _, attr := range append([]string{attrPoster}, sourceAttrs...) {
			v, ok := s.Attr(attr)
			if !ok {
				continue
			}
			changed = true
			if strings.HasSuffix(attr, "srcset") {
				s.SetAttr(attr, mapSrcset(v, media))
				continue
			}
			s.SetAttr(attr, media(v))
		}
	})
	if !changed {
		return rich
	}
	out, err := doc.Find("body").Html()
	if err != nil {
		return rich
	}
	return out
}
