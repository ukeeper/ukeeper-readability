// Package rest implement http server with API
package rest

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	log "github.com/go-pkgz/lgr"
	"github.com/go-pkgz/rest"
	"github.com/go-pkgz/rest/logger"
	"github.com/go-pkgz/routegroup"
	"github.com/kennygrant/sanitize"
	"go.mongodb.org/mongo-driver/v2/bson"
	"golang.org/x/net/html"

	"github.com/ukeeper/ukeeper-readability/datastore"
	"github.com/ukeeper/ukeeper-readability/extractor"
)

const writeTimeout = 180 * time.Second

// shutdownTimeout is how long Run waits for in-flight requests after its context is canceled; a var so tests can shorten it
var shutdownTimeout = 10 * time.Second

// openAIBudget caps extraction plus OpenAI calls per request, so the response is written
// before writeTimeout drops the connection; a var so tests can shorten it
var openAIBudget = writeTimeout - 10*time.Second

// previewDeadline caps the extraction of a rule preview's test URLs, so the preview is written before
// writeTimeout drops the connection; a var so tests can shorten it
var previewDeadline = writeTimeout - 5*time.Second

// Server is a basic rest server providing access to store and invoking parser
type Server struct {
	Readability extractor.UReadability
	Version     string
	Token       string
	Credentials map[string]string

	indexPage *template.Template
	rulePage  *template.Template
}

// previewTags are the tags kept in the preview's rich content: the sanitizer defaults plus tables, figures and inline markup
var previewTags = []string{"h1", "h2", "h3", "h4", "h5", "h6", "div", "span", "hr", "p", "br", "b", "i", "strong", "em",
	"ol", "ul", "li", "a", "img", "pre", "code", "blockquote", "article", "section", "figure", "figcaption", "table",
	"thead", "tbody", "tfoot", "tr", "th", "td", "sup", "sub", "u", "s", "small", "mark", "dl", "dt", "dd", "cite", "q"}

// previewAttributes are the attributes kept in the preview's rich content: the sanitizer defaults plus table spans
// and list numbering
var previewAttributes = []string{"id", "class", "src", "href", "title", "alt", "name", "rel", "rowspan", "colspan",
	"start", "value"}

// previewHTML makes rich content safe to render in the admin preview. a custom rule returns the page's own markup,
// scripts and event handlers included, so only whitelisted tags and attributes are kept; markup the sanitizer
// can't parse is shown as escaped text
func previewHTML(rich string) template.HTML {
	clean, err := sanitize.HTMLAllowing(withoutHiddenMarkup(rich), previewTags, previewAttributes)
	if err != nil {
		log.Printf("[WARN] can't sanitize preview content, %v", err)
		return template.HTML(template.HTMLEscapeString(rich)) //nolint:gosec // escaped above
	}
	return template.HTML(clean) //nolint:gosec // whitelisted tags and attributes only, no scripts or event handlers
}

// withoutHiddenMarkup drops <noscript> and <template> elements with their contents. A browser with scripts on
// doesn't show them, and the sanitizer would print the markup inside them as text. Every other token is copied
// as it is: parsing the fragment as a document would drop table rows selected without their table
func withoutHiddenMarkup(rich string) string {
	z := html.NewTokenizer(strings.NewReader(rich))
	var b strings.Builder
	depth := 0 // nesting of hidden elements around the current token
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			return b.String()
		}
		if tt == html.StartTagToken || tt == html.EndTagToken {
			if name, _ := z.TagName(); string(name) == "noscript" || string(name) == "template" {
				if tt == html.StartTagToken {
					depth++
				} else if depth > 0 {
					depth--
				}
				continue
			}
		}
		if depth == 0 {
			_, _ = b.Write(z.Raw()) // strings.Builder never fails
		}
	}
}

// JSON is a map alias, just for convenience
type JSON map[string]any

// Run the listen and request's router, activate rest server. It blocks until ctx is canceled, then waits up to
// shutdownTimeout for in-flight requests to finish. It returns the error that stopped the listener, or a
// shutdown error, and nil after a clean shutdown
func (s *Server) Run(ctx context.Context, address string, port int, frontendDir string) error {
	log.Printf("[INFO] activate rest server on %s:%d", address, port)

	_ = os.Mkdir(filepath.Join(frontendDir, "components"), 0o700)
	t := template.Must(template.ParseGlob(filepath.Join(frontendDir, "components", "*.gohtml")))
	s.rulePage = template.Must(template.Must(t.Clone()).ParseFiles(filepath.Join(frontendDir, "rule.gohtml")))
	s.indexPage = template.Must(template.Must(t.Clone()).ParseFiles(filepath.Join(frontendDir, "index.gohtml")))
	httpServer := &http.Server{
		Addr:              fmt.Sprintf("%s:%d", address, port),
		Handler:           s.routes(frontendDir),
		ReadHeaderTimeout: 5 * time.Second,
		// WriteTimeout is server-wide rather than per-route because the extraction endpoints
		// are the only potentially long-running handlers (other handlers — static files, rule
		// CRUD, /ping — finish in milliseconds and are unaffected by this ceiling). 180s covers
		// the worst-case Cloudflare path: a direct fetch of up to 30s refused with 403 or 429
		// (--cf-fallback), then 1 CF request + 2 retries with 11s/22s exponential backoff + up
		// to 30s per CF request. OpenAI calls get only what remains of
		// openAIBudget after extraction. If extraction ever moves off the server-wide
		// timeout, wrap only those routes with http.TimeoutHandler instead.
		WriteTimeout: writeTimeout,
		IdleTimeout:  30 * time.Second,
	}
	listenErr := make(chan error, 1)
	go func() { listenErr <- httpServer.ListenAndServe() }()

	select {
	case err := <-listenErr:
		return fmt.Errorf("http server on %s: %w", httpServer.Addr, err)
	case <-ctx.Done():
	}

	log.Print("[INFO] shutting down http server")
	// ctx is already canceled, so the wait for in-flight requests gets a fresh deadline
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("http server shutdown: %w", err)
	}
	if err := <-listenErr; err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("http server on %s: %w", httpServer.Addr, err)
	}
	log.Print("[INFO] http server shutdown completed")
	return nil
}

func (s *Server) routes(frontendDir string) http.Handler {
	router := routegroup.New(http.NewServeMux())

	router.Use(rest.Recoverer(log.Default()))
	router.Use(rest.RealIP)
	router.Use(rest.AppInfo("ureadability", "Umputun", s.Version), rest.Ping)
	router.Use(rest.Throttle(50))
	router.Use(requestLogger)

	router.Route(func(api *routegroup.Bundle) {
		api.Mount("/api").Route(func(api *routegroup.Bundle) {
			api.HandleFunc("GET /content/v1/parser", s.extractArticleEmulateReadability)
			api.HandleFunc("POST /extract", s.extractArticle)
			api.HandleFunc("POST /extract-html", s.extractSuppliedHTML)
			api.HandleFunc("POST /auth", s.authFake)

			// add protected group with its own set of middlewares
			protectedGroup := api.Group()
			protectedGroup.Use(basicAuth("ureadability", s.Credentials))
			protectedGroup.HandleFunc("POST /rule", s.saveRule)
			protectedGroup.HandleFunc("POST /toggle-rule/{id}", s.toggleRule)
			protectedGroup.HandleFunc("POST /preview", s.handlePreview)
			protectedGroup.HandleFunc("POST /content-parsed-wrong", s.contentParsedWrong)
		})
	})

	router.HandleFunc("GET /", s.handleIndex)
	router.HandleFunc("GET /add/", s.handleAdd)
	router.HandleFunc("GET /edit/{id}", s.handleEdit)

	_ = os.Mkdir(filepath.Join(frontendDir, "static"), 0o700)
	router.HandleFiles("/", http.Dir(filepath.Join(frontendDir, "static")))
	return router
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	rules := s.Readability.Rules.All(r.Context())
	data := struct {
		Title string
		Rules []datastore.Rule
	}{
		Title: "Правила",
		Rules: rules,
	}
	err := s.indexPage.ExecuteTemplate(w, "base.gohtml", data)
	if err != nil {
		log.Printf("[WARN] failed to render index template, %v", err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
}

func (s *Server) handleAdd(w http.ResponseWriter, _ *http.Request) {
	data := struct {
		Title string
		Rule  datastore.Rule
	}{
		Title: "Добавление правила",
		Rule:  datastore.Rule{}, // empty rule for the form
	}
	err := s.rulePage.ExecuteTemplate(w, "base.gohtml", data)
	if err != nil {
		log.Printf("[WARN] failed to render add template, %v", err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
}

func (s *Server) handleEdit(w http.ResponseWriter, r *http.Request) {
	id := getBid(r.PathValue("id"))
	rule, found := s.Readability.Rules.GetByID(r.Context(), id)
	if !found {
		http.Error(w, "Rule not found", http.StatusNotFound)
		return
	}
	data := struct {
		Title string
		Rule  datastore.Rule
	}{
		Title: "Редактирование правила",
		Rule:  rule,
	}
	err := s.rulePage.ExecuteTemplate(w, "base.gohtml", data)
	if err != nil {
		log.Printf("[WARN] failed to render edit template, %v", err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
}

func (s *Server) extractArticle(w http.ResponseWriter, r *http.Request) {
	artRequest := extractor.Response{}
	if err := rest.DecodeJSON(r, &artRequest); err != nil {
		rest.SendErrorJSON(w, r, log.Default(), http.StatusInternalServerError, err, "can't parse request")
		return
	}

	if artRequest.URL == "" {
		rest.SendErrorJSON(w, r, log.Default(), http.StatusBadRequest, nil, "url parameter is required")
		return
	}

	res, err := s.Readability.Extract(r.Context(), artRequest.URL)
	if sendTargetStatusError(w, err) {
		return
	}
	if err != nil {
		rest.SendErrorJSON(w, r, log.Default(), extractErrorStatus(err), err, "can't extract content")
		return
	}

	rest.RenderJSON(w, &res)
}

// maxSuppliedHTML limits the request to /api/extract-html, a heavy page without its scripts is a few MiB
const maxSuppliedHTML = 16 << 20

// extractSuppliedHTML extracts the article from the html a client sends with the page URL, such as a page behind
// a login as the reader's browser shows it, without fetching the page
func (s *Server) extractSuppliedHTML(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxSuppliedHTML)
	req := struct {
		URL  string `json:"url"`
		HTML string `json:"html"`
	}{}
	if err := rest.DecodeJSON(r, &req); err != nil {
		if tooBig := (*http.MaxBytesError)(nil); errors.As(err, &tooBig) {
			rest.SendErrorJSON(w, r, log.Default(), http.StatusRequestEntityTooLarge, err, "request is too large")
			return
		}
		rest.SendErrorJSON(w, r, log.Default(), http.StatusBadRequest, err, "can't parse request")
		return
	}
	if req.URL == "" || strings.TrimSpace(req.HTML) == "" {
		rest.SendErrorJSON(w, r, log.Default(), http.StatusBadRequest, nil, "url and html are required")
		return
	}

	res, err := s.Readability.ExtractHTML(r.Context(), req.URL, req.HTML)
	if err != nil {
		rest.SendErrorJSON(w, r, log.Default(), http.StatusBadRequest, err, "can't extract content")
		return
	}
	rest.RenderJSON(w, &res)
}

// requestLogger logs every request, with its body except on /api/extract-html: the page sent there may be one only
// its reader can see, a paid post for example, and stays out of the log
func requestLogger(next http.Handler) http.Handler {
	withBody := logger.New(logger.Log(log.Default()), logger.WithBody, logger.Prefix("[INFO]")).Handler(next)
	noBody := logger.New(logger.Log(log.Default()), logger.Prefix("[INFO]")).Handler(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// matched loosely, so a path the mux answers with a redirect or an error keeps its body out of the log too
		if strings.Contains(strings.ToLower(r.URL.Path), "extract-html") {
			noBody.ServeHTTP(w, r)
			return
		}
		withBody.ServeHTTP(w, r)
	})
}

// extractArticleEmulateReadability emulates readability API parse - https://www.readability.com/api/content/v1/parser?token=%s&url=%s
// if token is not set for application, it won't be checked
func (s *Server) extractArticleEmulateReadability(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	if !s.checkToken(w, r) {
		return
	}

	summary, _ := strconv.ParseBool(r.URL.Query().Get("summary"))
	if summary {
		if s.Readability.OpenAI == nil {
			rest.SendErrorJSON(w, hideToken(r), log.Default(), http.StatusBadRequest, nil, "OpenAI key is not set")
			return
		}
		// summaries cost money per call, so they are never served without a token
		if s.Token == "" {
			rest.SendErrorJSON(w, hideToken(r), log.Default(), http.StatusBadRequest, nil,
				"summary generation requires token, but token is not set for the server")
			return
		}
	}

	extractURL := r.URL.Query().Get("url")
	if extractURL == "" {
		rest.SendErrorJSON(w, hideToken(r), log.Default(), http.StatusExpectationFailed, nil, "no url passed")
		return
	}

	res, err := s.Readability.Extract(r.Context(), extractURL)
	if sendTargetStatusError(w, err) {
		return
	}
	if err != nil {
		rest.SendErrorJSON(w, hideToken(r), log.Default(), extractErrorStatus(err), err, "can't extract content")
		return
	}

	if summary {
		ctx, cancel := context.WithDeadline(r.Context(), start.Add(openAIBudget))
		defer cancel()
		if res.Summary, err = s.Readability.GenerateSummary(ctx, res.Content); err != nil {
			rest.SendErrorJSON(w, hideToken(r), log.Default(), http.StatusInternalServerError, err, "can't generate summary")
			return
		}
	}

	rest.RenderJSON(w, &res)
}

// contentParsedWrong asks OpenAI for a selector of the article on a page the parser got wrong.
// The selector is stored as a disabled rule when the domain has none; it is always returned with
// the page extracted by it, so it can be tried in the rule preview before it is enabled.
func (s *Server) contentParsedWrong(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	extractURL := r.URL.Query().Get("url")
	if extractURL == "" {
		rest.SendErrorJSON(w, r, log.Default(), http.StatusBadRequest, nil, "url parameter is required")
		return
	}

	ctx, cancel := context.WithDeadline(r.Context(), start.Add(openAIBudget))
	defer cancel()
	res, err := s.Readability.SuggestRule(ctx, extractURL)
	if sendTargetStatusError(w, err) {
		return
	}
	switch {
	case errors.Is(err, extractor.ErrOpenAIDisabled):
		rest.SendErrorJSON(w, r, log.Default(), http.StatusBadRequest, nil, "OpenAI key is not set")
	case errors.Is(err, extractor.ErrNoSelector):
		rest.SendErrorJSON(w, r, log.Default(), http.StatusUnprocessableEntity, err, "can't find a selector for this page")
	case errors.Is(err, extractor.ErrBinaryContent):
		rest.SendErrorJSON(w, r, log.Default(), http.StatusBadRequest, err, "can't extract content")
	case err != nil:
		rest.SendErrorJSON(w, r, log.Default(), http.StatusInternalServerError, err, "can't suggest a rule")
	default:
		rest.RenderJSON(w, res)
	}
}

// generates previews for the provided test URLs
func (s *Server) handlePreview(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	err := r.ParseForm()
	if err != nil {
		http.Error(w, "Failed to parse form", http.StatusBadRequest)
		return
	}

	testURLs := splitTrimLines(r.FormValue("test_urls"))
	content := strings.TrimSpace(r.FormValue("content"))
	log.Printf("[INFO] test urls: %v", testURLs)
	log.Printf("[INFO] custom rule: %v", content)

	// the rule as the form would save it, its fetch checkboxes included (an unticked one is not sent), so the
	// preview shows what saving gives and not the stored rule
	tempRule := &datastore.Rule{
		Enabled:       true,
		Content:       content,
		Excludes:      splitTrimLines(r.FormValue("excludes")),
		UseCloudflare: r.FormValue("use_cloudflare") == checkboxOn,
		UseArchive:    r.FormValue("use_archive") == checkboxOn,
	}

	// test URLs are extracted until previewDeadline, so slow ones (a Cloudflare fallback with its retries for
	// each of them) cut the preview short instead of losing the whole response to writeTimeout
	extractCtx, cancelExtract := context.WithDeadline(r.Context(), start.Add(previewDeadline))
	defer cancelExtract()

	responses := make([]extractor.Response, 0, len(testURLs))
	var failed []string // messages for test URLs whose page answered 4xx or 5xx, the archive failed, or the deadline left unchecked
	for _, url := range testURLs {
		if extractCtx.Err() != nil {
			failed = append(failed, fmt.Sprintf("%s: not checked, preview time limit reached", url))
			continue
		}
		log.Printf("[DEBUG] custom rule provided for %s: %v", url, tempRule)
		result, e := s.Readability.ExtractByRule(extractCtx, url, tempRule)
		if statusErr, ok := errors.AsType[*extractor.TargetStatusError](e); ok {
			// shown in the preview, so a dead test URL is visible instead of silently missing
			log.Printf("[WARN] failed to extract content for %s: %v", url, e)
			failed = append(failed, fmt.Sprintf("%s: returned %s", url, statusErr.Status)) // submitted url, not the redirect target
			continue
		}
		if e != nil {
			log.Printf("[WARN] failed to extract content for %s: %v", url, e)
			switch {
			case extractCtx.Err() != nil:
				failed = append(failed, fmt.Sprintf("%s: not checked, preview time limit reached", url))
			case errors.Is(e, extractor.ErrArchive): // shown, so a page without an archived copy is visible
				failed = append(failed, fmt.Sprintf("%s: %v", url, e))
			default: // other failures are only logged, as before
			}
			continue
		}
		responses = append(responses, *result)
	}

	// summaries run after every extraction so they only spend what is left of the budget;
	// once it is gone, the remaining previews render without a summary
	summaryCtx, cancel := context.WithDeadline(r.Context(), start.Add(openAIBudget))
	defer cancel()
	for i := range responses {
		if s.Readability.OpenAI == nil || summaryCtx.Err() != nil {
			break
		}
		var e error
		if responses[i].Summary, e = s.Readability.GenerateSummary(summaryCtx, responses[i].Content); e != nil {
			log.Printf("[WARN] failed to generate summary for preview of %s: %v", responses[i].URL, e)
		}
	}

	// create a new type where Rich would be type template.HTML instead of string,
	// so the sanitized markup renders in the template
	type result struct {
		Title   string
		Excerpt string
		Rich    template.HTML
		Content string
		Summary string // model output, escaped by the template
	}

	results := make([]result, 0, len(responses))
	for i := range responses {
		r := &responses[i]
		results = append(results, result{
			Title:   r.Title,
			Excerpt: r.Excerpt,
			Rich:    previewHTML(r.Rich),
			Content: r.Content,
			Summary: r.Summary,
		})
	}

	data := struct {
		Results []result
		Failed  []string
	}{
		Results: results,
		Failed:  failed,
	}

	err = s.rulePage.ExecuteTemplate(w, "preview.gohtml", data)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
}

// checkboxOn is the value a checked checkbox of the rule form sends
const checkboxOn = "true"

// saveRule upsert rule, forcing enabled=true
func (s *Server) saveRule(w http.ResponseWriter, r *http.Request) {
	err := r.ParseForm()
	if err != nil {
		http.Error(w, "Failed to parse form", http.StatusBadRequest)
		return
	}
	rule := datastore.Rule{
		Enabled:       true,
		ID:            getBid(r.FormValue("id")),
		Domain:        r.FormValue("domain"),
		Author:        r.FormValue("author"),
		Content:       r.FormValue("content"),
		MatchURLs:     splitTrimLines(r.FormValue("match_url")),
		Excludes:      splitTrimLines(r.FormValue("excludes")),
		TestURLs:      splitTrimLines(r.FormValue("test_urls")),
		UseCloudflare: r.FormValue("use_cloudflare") == checkboxOn,
		UseArchive:    r.FormValue("use_archive") == checkboxOn,
	}

	// return error in case domain is not set
	if rule.Domain == "" {
		http.Error(w, "Domain is required", http.StatusBadRequest)
		return
	}

	srule, err := s.Readability.Rules.Save(r.Context(), rule)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("HX-Redirect", "/")
	rest.RenderJSON(w, &srule)
}

func (s *Server) toggleRule(w http.ResponseWriter, r *http.Request) {
	id := getBid(r.PathValue("id"))
	rule, found := s.Readability.Rules.GetByID(r.Context(), id)
	if !found {
		log.Printf("[WARN] rule not found for id: %s", id.Hex())
		http.Error(w, "Rule not found", http.StatusNotFound)
		return
	}

	rule.Enabled = !rule.Enabled
	var err error
	if rule.Enabled {
		_, err = s.Readability.Rules.Save(r.Context(), rule)
	} else {
		err = s.Readability.Rules.Disable(r.Context(), id)
	}

	if err != nil {
		log.Printf("[ERROR] failed to toggle rule: %v", err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	err = s.indexPage.ExecuteTemplate(w, "rule-row", rule)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
}

// extractErrorStatus is the status of the answer to an extraction that failed: 503 when the Wayback Machine or
// Cloudflare Browser Rendering was unavailable for now, so a caller knows to ask again later, and 400 for content
// that can't be extracted
func extractErrorStatus(err error) int {
	if errors.Is(err, extractor.ErrUnavailable) {
		return http.StatusServiceUnavailable
	}
	return http.StatusBadRequest
}

// sendTargetStatusError answers 424 Failed Dependency with {"error": "<url> returned 404 Not Found", "target_status": 404}
// when err is a *extractor.TargetStatusError, and returns false without writing anything otherwise.
// it does not log: the retriever already logs the target URL and status, and the request URL can hold the token
func sendTargetStatusError(w http.ResponseWriter, err error) bool {
	statusErr, ok := errors.AsType[*extractor.TargetStatusError](err)
	if !ok {
		return false
	}
	// rest.RenderJSON sets the content type only after the status is written, so set it first
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusFailedDependency)
	rest.RenderJSON(w, JSON{"error": statusErr.Error(), "target_status": statusErr.Code})
	return true
}

// authFake just a dummy post request used for external check for protected resource
func (s *Server) authFake(w http.ResponseWriter, _ *http.Request) {
	t := time.Now()
	rest.RenderJSON(w, JSON{"pong": t.Format("20060102150405")})
}

// splitTrimLines splits a textarea value into lines, trims surrounding whitespace (including the
// \r that browsers send as part of \r\n line endings) and drops empty lines.
func splitTrimLines(s string) []string {
	raw := strings.Split(s, "\n")
	out := make([]string, 0, len(raw))
	for _, line := range raw {
		if v := strings.TrimSpace(line); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func getBid(id string) bson.ObjectID {
	bid, err := bson.ObjectIDFromHex(id)
	if err != nil {
		return bson.NilObjectID
	}
	return bid
}

// checkToken validates the token query parameter if the server has a token configured.
// returns true if auth passed, false if the request was rejected.
func (s *Server) checkToken(w http.ResponseWriter, r *http.Request) bool {
	token := r.URL.Query().Get("token")
	if s.Token != "" && token == "" {
		rest.SendErrorJSON(w, hideToken(r), log.Default(), http.StatusExpectationFailed, nil, "no token passed")
		return false
	}
	if s.Token != "" && subtle.ConstantTimeCompare([]byte(s.Token), []byte(token)) == 0 {
		rest.SendErrorJSON(w, hideToken(r), log.Default(), http.StatusUnauthorized, nil, "wrong token passed")
		return false
	}
	return true
}

// hideToken returns a copy of r for rest.SendErrorJSON, which logs the request URL whole, with the value of its
// token query parameter masked, the key matched in any case, as the request logger masks it. a pair of the query
// that does not parse, such as one ending in a semicolon, is left out, since it may hold a token the parser missed
func hideToken(r *http.Request) *http.Request {
	if r.URL.RawQuery == "" {
		return r
	}
	q := r.URL.Query() // the pairs that parse
	for key, values := range q {
		if strings.EqualFold(key, "token") {
			for i := range values {
				values[i] = "********"
			}
		}
	}
	masked := r.Clone(r.Context())
	masked.URL.RawQuery = q.Encode()
	return masked
}

// basicAuth returns a piece of middleware that will allow access only
// if the provided credentials match within the given service
// otherwise, it will return a 401 and not call the next handler.
// source: https://github.com/99designs/basicauth-go/blob/master/basicauth.go
func basicAuth(realm string, credentials map[string]string) func(http.Handler) http.Handler {
	unauthorized := func(w http.ResponseWriter, realm string) {
		w.Header().Add("WWW-Authenticate", fmt.Sprintf("Basic realm=%q", realm))
		w.WriteHeader(http.StatusUnauthorized)
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			username, password, ok := r.BasicAuth()
			if !ok {
				unauthorized(w, realm)
				return
			}

			validPassword, userFound := credentials[username]
			validPasswordBytes := []byte(validPassword)
			if !userFound {
				unauthorized(w, realm)
				return
			}
			// take the same amount of time if the lengths are different
			// this is required since ConstantTimeCompare returns immediately when slices of different length are compared
			if len(password) != len(validPassword) {
				subtle.ConstantTimeCompare(validPasswordBytes, validPasswordBytes)
			}
			if subtle.ConstantTimeCompare([]byte(password), validPasswordBytes) == 0 {
				unauthorized(w, realm)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
