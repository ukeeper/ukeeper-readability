# AGENTS.md

This file provides guidance to coding agents working with code in this repository.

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
- Fetch plan (`plan` in `extractor/readability.go`): decided once per extraction from the request URL, the rule and the routing settings: the address to fetch (a site's `fetchURL`, unless a rule with a selector applies or a `browser` site has no `CFRetriever`), the retriever (the Wayback Machine for a rule with `UseArchive`, ahead of everything; else `CFRetriever` when it is set and `CFRouteAll`, the rule's `UseCloudflare` or a `browser` site asks; else the default), and whether a 403 or 429 is retried through Cloudflare (`CFFallback`, default retriever only). `TestPlan` holds the table.
- Site handlers (`extractor/site.go`): a `site` has `name`, `owns` (host), `match` (page), `fetchURL`, `browser` and `article`; `var sites = []site{reddit{}, hackerNews{}}`. `siteArticle` (`makerFor`: site by the final URL, else the request URL, else `discourse` by the page's markup) turns the page into an `<article>` read with `siteArticleRule`; a rule with a selector reads the page itself while its selector finds an article, and the site's code takes over when it does not; a page `article` cannot read goes to readeck with a warning. Discussions render through the shared `renderComments` (head in bold, replies nested in blockquotes, at most `maxCommentDepth` = 8 deep; deeper replies follow at that depth); `cleanFragment` cleans a post or comment text and takes the punctuation after a bare address out of the link a site made of it, as Reddit's `[https://example.com/a/]` (`trimAutolink`). Each site's pages under `extractor/testdata/sites/<name>/<case>.html` have the expected article in `<case>.golden.html` (`TestSiteGolden`; rewrite with `go test ./extractor -run TestSiteGolden -update` and read the diff). Fixtures keep the site's real markup with invented text, since the repository is public.
- Reddit (`extractor/reddit.go`, `browser`): every Reddit URL goes through `CFRetriever` when it is set; old.reddit.com and other Reddit hosts move to www.reddit.com (`redditPageURL`), and the rendered shreddit page becomes the post and its nested comments (`redditArticle`). A rule with `UseCloudflare` and an empty selector only routes its domain through Cloudflare; a redd.it short link with no final URL from Cloudflare takes the post's permalink as the response URL (`isRedditShortLink`).
- Hacker News (`extractor/hackernews.go`): item pages are read from the page itself, not the Algolia API, since only the page gives the ranked comment order; comment depth comes from the `indent` attribute (`nestComments`), a deleted, flagged or dead comment keeps only its replies (HN may still give its text, collapsed), a poll lists its options with their points, a comment's own page links the story it is on, and a thread's later pages are a "More comments" link.
- Discourse (`extractor/discourse.go`): an `articleMaker` but no `site`, since a forum can be on any host; it is known by the `generator` meta tag and the crawler markup (`.crawler-post`), which Discourse puts in `<noscript>` for browsers and in the body for crawlers, the Wayback Machine included. readeck can drop all replies of that markup, or the author of the first post, so the posts are rebuilt with `renderComments`. A page on which a script has drawn posts (`.topic-post`) goes to readeck: `<noscript>` may hold the topic the reader came from. `<noscript>` is read nowhere else.
- `extractor.ArchiveRetriever` (`extractor/archive.go`): newest Wayback Machine copy that answered 200 (CDX index, then the raw `id_` copy); every error wraps `ErrArchive`. Its `RetrieveResult.MediaPrefix` (the `im_` copies) is applied by `parse` after `extractPics` (`prefixMedia`), so the page is never rewritten before charset decoding. `plan` uses it for a rule with `UseArchive`, ahead of every Cloudflare setting; `UReadability.Archive` overrides it in tests.
- `extractor.SuggestRule` (`extractor/improve.go`) backs `POST /api/content-parsed-wrong`: the model suggests a selector from a page outline (`extractor/outline.go`), the selector is checked against the page, and it is stored as a disabled rule when the domain has none. It never runs during normal extraction, and it refuses any host a site handler owns (`siteOwning`), before and after the fetch, and any page of a Discourse forum, since a selector rule there would replace the site's code on every page.
- `extractor.OpenAIClient` and `extractor.Summaries` (defined in `extractor/summary.go`): the go-openai client and the summary cache (`datastore.SummariesDAO`, TTL index on `expires_at`). `UReadability.OpenAI` is set only when `--openai.api-key` is given; nil means OpenAI features (summaries, `SuggestRule`) are off. Mocks in `extractor/mocks/`; moq cannot read Go 1.27 export data, so regenerate them with a newer moq or edit by hand.

Optional OpenAI flags, all in the `--openai.*` group: `api-key` / `OPENAI_API_KEY` (enables summaries and selector suggestions), `model` / `OPENAI_MODEL` (default `gpt-6-luna`), `summary-prompt`, `max-content-length` (characters, default 10000).

## Where a site fix goes

| the problem | the fix |
|---|---|
| the article is in another container, or the page holds clutter around it | a rule: `content` selector and `excludes` (data in MongoDB, edited in the web UI) |
| the site refuses the fetch, or needs a browser | a rule flag: `use_cloudflare` or `use_archive` |
| the page has to be rebuilt to be read, as a discussion of nested comments | a site handler in `extractor/` behind `site`, with a case under `testdata/sites/<name>/`; for one platform across many domains, an `articleMaker` that `makerFor` picks by markup, as `discourse` |
| one platform across many domains, recognised by its markup (Substack, a CMS), whose pages readeck reads once prepared | a readeck preparation pass in `extractor/readability.go`, keyed on markup |
| what a Kindle or an EPUB cannot take (layout tables, invalid links, long titles) | a pass in ukeeper-worker's converter, never here |

`Response.Parser` (`parser` in the JSON) says what read an article: `site:<name>`, `rule`, `readeck`, `readeck-hidden` or `media-only`, so a book that came out wrong shows which path to fix.

`Response.DatePublished` and `DateModified` (`date_published`, `date_modified`) come from `pageDates` in `extractor/dates.go`, for every parser alike, from the page `parse` gets. A wrong date is worse than none: a source that states several days is passed over, a new source must name the page's own date by its markup, a marked date counts only when it belongs to the article with the page's `h1` or the one marked as its main one (`aroundArticle`), and `Last-Modified` is never one. A site handler passes the item's time through `publishedTag`.

## Content Extraction Flow

1. Fetch URL via `Retriever` interface (default: HTTP GET with 30s timeout, Safari user-agent, follows redirects; optional: Cloudflare Browser Rendering for JS-heavy sites). A 4xx/5xx from the target (HTTP status after redirects, or `meta.status` from Cloudflare) is returned as `*extractor.TargetStatusError`; API handlers answer 424 with `{"error", "target_status"}` via `sendTargetStatusError` in `rest/server.go`. When the Wayback Machine or Cloudflare itself is unavailable for now (429 after Cloudflare's retries, 5xx, no answer or an answer cut short), the error wraps `extractor.ErrUnavailable`, which `extractErrorStatus` answers with 503 so the caller asks again; `retrieveFallback` returns it in place of the original refusal. The HTTP retriever also refuses an image, PDF or `application/octet-stream` answer before reading the body, with an error wrapping `extractor.ErrBinaryContent`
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
