# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Project

ukeeper-readability is a Go web service that extracts article content from URLs using readability parsing. It has a MongoDB-backed rule system for per-domain custom CSS selectors, a JSON API, and an HTMX-driven web UI for managing extraction rules.

## Build and Development

```bash
go build -o ukeeper-readability .
go test -timeout=60s -race ./...              # all tests (datastore tests use testcontainers)
go test -timeout=60s -run TestName ./rest/     # single test
golangci-lint run --max-issues-per-linter=0 --max-same-issues=0  # lint from repo root
```

The `revision` variable in `main.go` is injected at build time: `-ldflags "-X main.revision=<version>"`.

Optional Cloudflare Browser Rendering flags (when both are set, uses `CloudflareRetriever` instead of default HTTP):
- `--cf-account-id` / `CF_ACCOUNT_ID` — Cloudflare account ID
- `--cf-api-token` / `CF_API_TOKEN` — Cloudflare API token with Browser Rendering Edit permission
- `--cf-fallback` / `CF_FALLBACK` — retry through Cloudflare when the default retriever gets 403 or 429 (`useCFFallback`, `retrieveFallback` in `extractor/readability.go`)

`main_test.go` is gated behind `ENABLE_MONGO_TESTS=true` and needs MongoDB on localhost:27017. All other packages test independently — `datastore/` spins up MongoDB via testcontainers automatically.

## Architecture

```
main.go        → CLI flags (jessevdk/go-flags), wiring, startup
datastore/     → MongoDB access (RulesDAO/Rule, SummariesDAO/Summary)
extractor/     → URL fetching, content extraction, charset conversion
  mocks/       → moq-generated mocks for Rules, Summaries, OpenAIClient
rest/          → HTTP server, routing (go-pkgz/routegroup), handlers, basicAuth
web/           → Go HTML templates (HTMX v2), static assets
```

**Dependency flow:** `main → datastore, extractor, rest`; `rest → datastore, extractor`; `extractor → datastore` (Rule type + Rules interface).

**Key interfaces:**
- `extractor.Rules` (defined consumer-side in `extractor/readability.go`), implemented by `datastore.RulesDAO`. Mock generated with `//go:generate moq` in extractor package.
- `extractor.Retriever` (defined in `extractor/retriever.go`) — abstracts URL content fetching. Two implementations: `HTTPRetriever` (default, standard HTTP GET with Safari user-agent) and `CloudflareRetriever` (Cloudflare Browser Rendering API for JS-rendered pages). When `UReadability.Retriever` is nil, defaults to `HTTPRetriever`.
- Reddit (`extractor/reddit.go`): `routesToCF` sends every Reddit URL through `CFRetriever` when it is set, whatever the rules say; `fetch` moves old.reddit.com and other Reddit hosts to www.reddit.com (`redditPageURL`), and `extractWithRules` turns the rendered shreddit page into an `<article>` with the post and its nested comments (`redditArticle`), unless a rule with a selector applies. A rule with `UseCloudflare` and an empty selector only routes its domain through Cloudflare; a redd.it short link with no final URL from Cloudflare takes the post's permalink as the response URL (`isRedditShortLink`).
- `extractor.ArchiveRetriever` (`extractor/archive.go`): newest Wayback Machine copy that answered 200 (CDX index, then the raw `id_` copy); every error wraps `ErrArchive`. Its `RetrieveResult.MediaPrefix` (the `im_` copies) is applied by `parse` after `extractPics` (`prefixMedia`), so the page is never rewritten before charset decoding. `pickRetriever` uses it for a rule with `UseArchive`, ahead of every Cloudflare setting; `UReadability.Archive` overrides it in tests.
- `extractor.SuggestRule` (`extractor/improve.go`) backs `POST /api/content-parsed-wrong`: the model suggests a selector from a page outline (`extractor/outline.go`), the selector is checked against the page, and it is stored as a disabled rule when the domain has none. It never runs during normal extraction.
- `extractor.OpenAIClient` and `extractor.Summaries` (defined in `extractor/summary.go`): the go-openai client and the summary cache (`datastore.SummariesDAO`, TTL index on `expires_at`). `UReadability.OpenAI` is set only when `--openai.api-key` is given; nil means OpenAI features (summaries, `SuggestRule`) are off. Mocks in `extractor/mocks/`; moq cannot read Go 1.27 export data, so regenerate them with a newer moq or edit by hand.

Optional OpenAI flags, all in the `--openai.*` group: `api-key` / `OPENAI_API_KEY` (enables summaries and selector suggestions), `model` / `OPENAI_MODEL` (default `gpt-6-luna`), `summary-prompt`, `max-content-length` (characters, default 10000).

## Content Extraction Flow

1. Fetch URL via `Retriever` interface (default: HTTP GET with 30s timeout, Safari user-agent, follows redirects; optional: Cloudflare Browser Rendering for JS-heavy sites). A 4xx/5xx from the target (HTTP status after redirects, or `meta.status` from Cloudflare) is returned as `*extractor.TargetStatusError`; API handlers answer 424 with `{"error", "target_status"}` via `sendTargetStatusError` in `rest/server.go`. The HTTP retriever also refuses an image, PDF or `application/octet-stream` answer before reading the body, with an error wrapping `extractor.ErrBinaryContent`
2. Take the charset from a byte order mark, the Content-Type header or a `<meta>` tag, in that order, and convert to UTF-8; a page that declares no known charset is kept as is (`toUtf8` in `extractor/text.go`)
3. Look up custom CSS selector rule from MongoDB by domain; a rule with non-blank `match_url` entries applies only to URLs containing one of them (`Rule.MatchesURL`)
4. If rule found → extract via goquery CSS selector, minus the elements matching its `excludes` selectors; if fails → fall back to general parser
5. If no rule → general parser: `codeberg.org/readeck/go-readability/v2` (a port of Mozilla Readability.js), with the page prepared first (`prepareForReadeck`: `aria-hidden` removed from paragraphs and iframes, since some sites hide the article that way until a script runs; a paragraph or div with no text that holds video, audio or an iframe becomes a figure, which readeck keeps;) and every embed kept, not only known video sites. `keepPictures` then unwraps inline formatting around a link in a figure caption (readeck deletes a figure whose caption is mostly a link inside formatting), shows a hidden tab panel that holds a figure with a picture and some text, and replaces a button holding a picture with alt text which the page shows nowhere else (outside buttons, templates and hidden elements) with what it holds, since readeck deletes buttons; icons (svg, or declared under 64 px), tabs and buttons inside links stay with readeck; a picture in a closed dialog such as a lightbox counts as shown, since readeck keeps the dialog; pictures count as the same when their sources differ only by a `/cdn-cgi/image/` proxy, resize query parameters or a size suffix (`pictureKey`). When it changes the page, readeck also parses the page without it, and that result wins unless the other keeps every picture and every piece of text it has (`keepsPictures`, `keepsText`); `readeckArticle` also returns the text length of that plain parse, which decides the hidden-article pass below. When readeck finds no article, or one with under 250 characters of text (a page that hides its article until a script shows it), the page is parsed again with hidden elements shown (`showHidden`) and the longer text wins; a page with no article gives empty content, not an error, and one on which readeck finds no text but which holds pictures, video or embeds gives its `<article>` (else `<body>`) without scripts as rich content (`mediaOnly`). On Substack posts the footnote references are replaced by placeholders while readeck parses and put back after, and the notes are taken out of the page and appended, with their pictures, to rich content under "Notes" (`extractor/footnotes.go`)
6. Normalize relative links to absolute, extract images concurrently (pick largest as lead image)

## Key Conventions

- Rule upsert is keyed on `domain` — one rule per domain. Rules are disabled (`enabled: false`), never deleted.
- `rest.Server.Readability` is `extractor.UReadability` by value (not pointer), with `Rules` interface field inside.
- `/api/content/v1/parser` requires the `token` query parameter when configured. Token comparison uses `subtle.ConstantTimeCompare`. Protected rule management routes use custom `basicAuth` middleware with constant-time comparison.
- Web UI text is in Russian — tests assert on Russian strings, don't change them.
- Middleware stack: Recoverer → RealIP → AppInfo+Ping → Throttle(50) → Logger.
- CI: `ci.yml` runs tests and lint in the `build` job (MongoDB via service container); `docker.yml` builds Docker images via `workflow_run` trigger after `build` succeeds (no tests inside Docker).
