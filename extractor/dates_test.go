package extractor

import (
	"encoding/json"
	"net/url"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPageDates(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	ld := func(s string) string { return `<script type="application/ld+json">` + s + `</script>` }
	tests := []struct {
		name, url, page     string
		published, modified string // RFC 3339, empty for none
	}{
		{name: "meta tags keep the page's offset", page: `<meta property="article:published_time" content="2024-07-29T23:30:00-07:00">
			<meta property="article:modified_time" content="2024-08-02T10:00:00.000Z">`,
			published: "2024-07-29T23:30:00-07:00", modified: "2024-08-02T10:00:00Z"},
		{name: "meta by name, in any case", page: `<meta name="Article:Published_Time" content="2024-07-29">`, published: "2024-07-29T00:00:00Z"},
		{name: "microdata of the page", page: `<div itemscope itemtype="https://schema.org/WebPage"><h1>T</h1>
			<meta itemprop="datePublished" content="2022-06-12T08:00:13-07:00"></div>`, published: "2022-06-12T08:00:13-07:00"},
		{name: "a mark on a page without a title", page: `<meta itemprop="datePublished" content="2022-06-12T08:00:13-07:00">`},
		{name: "the day an old document was made", page: `<meta name="DCTERMS.created" content="1945-05-08">`},
		{name: "arXiv's citation date", page: `<meta name="citation_date" content="2026/12/19">`, published: "2026-12-19T00:00:00Z"},
		{name: "JSON-LD", page: ld(`{"@type":"NewsArticle","datePublished":"2026-12-02T20:06:50Z","dateModified":"2026-12-07T20:06:50Z"}`),
			published: "2026-12-02T20:06:50Z", modified: "2026-12-07T20:06:50Z"},
		{name: "JSON-LD in a graph, with a list of types",
			page:      ld(`{"@graph":[{"@type":"WebSite"},{"@type":["Article","BlogPosting"],"datePublished":"2026-12-27"}]}`),
			published: "2026-12-27T00:00:00Z"},
		{name: "JSON-LD of a job is no article", page: ld(`{"@type":"JobPosting","datePublished":"2026-12-27"}`)},
		{name: "JSON-LD of a related article", page: ld(`{"@type":"WebPage","hasPart":[{"@type":"Article","datePublished":"2026-12-27"}]}`)},
		{name: "JSON-LD of several articles",
			page: ld(`[{"@type":"Article","datePublished":"2026-12-27"},{"@type":"Article","datePublished":"2026-12-20"}]`)},
		{name: "broken JSON-LD goes on to the next source", page: ld(`{"@type":"Article","datePublished":`) +
			`<h1>T</h1><time itemprop="datePublished" datetime="2025-01-27T00:00:00+00:00">January 27, 2025</time>`, published: "2025-01-27T00:00:00Z"},
		{name: "microdata in words", page: `<h1>T</h1><abbr itemprop="datePublished">Wednesday, December 23, 2026</abbr>`, published: "2026-12-23T00:00:00Z"},
		{name: "microformats", page: `<div class="h-entry"><h1>T</h1><time class="dt-published" datetime="2026-12-24 10:38:46 -0600">x</time>
			<time class="dt-updated" datetime="2026-12-26 10:38:46 -0600">x</time></div>`,
			published: "2026-12-24T10:38:46-06:00", modified: "2026-12-26T10:38:46-06:00"},
		{name: "a list of posts states many days", page: `<h1>Blog</h1><time class="dt-published" datetime="2026-12-24">x</time>
			<time class="dt-published" datetime="2026-12-20">x</time>`},
		{name: "a day in the address", url: "https://example.com/blog/2019/11/5/parse", published: "2019-11-05T00:00:00Z"},
		{name: "a dashed day in the address", url: "https://example.com/posts/2026-01-24-github-ipv6/", published: "2026-01-24T00:00:00Z"},
		{name: "no day in the address", url: "https://example.com/2026/12/progress-report"},
		{name: "digits that are no day in the address", url: "https://example.com/2026/99/99/x"},
		{name: "what the page says wins over the address", url: "https://example.com/2019/11/05/x",
			page: `<meta property="article:published_time" content="2019-11-06T01:00:00Z">`, published: "2019-11-06T01:00:00Z"},
		{name: "a time beside the title does not say what it is of",
			page: `<header><h1>Guide</h1><p>Last updated <time datetime="2026-12-23">December 23, 2026</time></p></header>`},
		{name: "the time of an event",
			page: `<header><h1>Talk</h1></header><dl><dt>Start</dt><dd><time datetime="2026-12-27T19:55:00+01:00">x</time></dd></dl>`},
		{name: "an event's day in the address", url: "https://example.com/Events/2026-05-14-go-meetup"},
		{name: "an event's day in the address, the page says it is one", url: "https://example.com/2026-05-14-go-meetup",
			page: ld(`{"@type":"MusicEvent","startDate":"2026-05-14"}`)},
		{name: "a festival's day in the address", url: "https://example.com/2026-07-10-summer-fest", page: ld(`{"@type":"Festival"}`)},
		{name: "the page's main entity is an event", url: "https://example.com/2026-05-14-go-meetup",
			page: ld(`{"@type":"WebPage","mainEntity":{"@type":"Event"}}`)},
		{name: "microdata of an event", url: "https://example.com/2026-05-14-go-meetup", page: `<div itemscope itemtype="https://schema.org/EventSeries"></div>`},
		{name: "an event named in a part of the address", url: "https://example.com/upcoming-events/2026-07-10-meetup"},
		{name: "an event in the title of a post", url: "https://example.com/2019/11/05/apple-event-recap/", published: "2019-11-05T00:00:00Z"},
		{name: "a comment does not outrank the article", page: ld(`{"@type":"Article","datePublished":"2024-01-01"}`) +
			`<div itemprop="comment" itemscope><meta itemprop="datePublished" content="2026-12-20T10:00:00Z">
			<meta itemprop="dateModified" content="2026-12-21T10:00:00Z"></div>`, published: "2024-01-01T00:00:00Z"},
		{name: "the date of a comment", page: `<article><h1>T</h1></article><div itemscope itemtype="https://schema.org/Comment">
			<p><time itemprop="datePublished" datetime="2024-05-01T10:00:00Z">x</time></p></div>`},
		{name: "the date of a review", page: `<h1>Product</h1><div itemprop="review"><meta itemprop="datePublished" content="2011-04-01"></div>`},
		{name: "the date of an article beside this one", page: `<h1>T</h1><aside><time class="entry-date" datetime="2024-05-01">x</time></aside>`},
		{name: "the date of another article", page: `<article><h1>T</h1><article><time class="published" datetime="2024-05-01">x</time></article></article>
			<div class="h-entry"><h2>Other</h2><time class="dt-published" datetime="2024-05-01">x</time></div>`},
		{name: "the article with the title among others", page: `<h1>The Daily</h1><div class="hentry"><article><h1>T</h1></article>
			<time class="published" datetime="2024-05-02">x</time></div><article><time class="published" datetime="2024-05-01">x</time></article>`,
			published: "2024-05-02T00:00:00Z"},
		{name: "the date of an article below a page without its own article", page: `<main><h1>Own</h1><p>x</p></main>
			<section><article><h3>Other</h3><time class="entry-date published" datetime="2024-05-01">x</time></article></section>`},
		{name: "the date of an article below one with a smaller title", page: `<article><h2>T</h2><p>x</p></article>
			<article><h3>Other</h3><time class="published" datetime="2024-05-01">x</time></article>`},
		{name: "the second article with a title", page: `<article><h1>T</h1></article>
			<article><h1>Related</h1><time class="published" datetime="2024-05-01">x</time></article>`},
		{name: "the title is in an article after another", page: `<h1>T</h1><article><time class="published" datetime="2024-01-01">x</time></article>
			<article><h1>Related</h1><time class="published" datetime="2024-05-01">x</time></article>`},
		{name: "a comment with a heading", page: `<article><h1>T</h1><div class="comment"><h1>Great</h1>
			<time itemprop="datePublished" datetime="2024-05-01">x</time></div></article>`},
		{name: "the date of a comment in RDFa", page: `<article typeof="Article"><h1>T</h1><div typeof="Comment">
			<time property="datePublished" datetime="2024-05-01">x</time></div></article>`},
		{name: "the date of a book in the article", page: `<article itemscope itemtype="https://schema.org/BlogPosting"><h1>What I read</h1>
			<div itemprop="about" itemscope itemtype="https://schema.org/Book"><span itemprop="datePublished">July 16, 1951</span></div></article>`},
		{name: "the page of a film", page: `<div itemscope itemtype="https://schema.org/Movie"><h1>Film</h1>
			<meta itemprop="datePublished" content="1999-03-31"></div>`},
		{name: "a post of a theme, with its author", page: `<article itemscope itemtype="https://schema.org/CreativeWork"><h1>T</h1>
			<span itemprop="author" itemscope itemtype="https://schema.org/Person">A</span>
			<time class="entry-date published" itemprop="datePublished" datetime="2024-05-01">x</time></article>`, published: "2024-05-01T00:00:00Z"},
		{name: "a theme that shows only the update", page: `<article><h1>T</h1>
			<time class="entry-date updated-date" datetime="2026-12-20">x</time></article>`},
		{name: "a theme that marks only the update", page: `<article><h1>T</h1>
			<time class="entry-date" itemprop="dateModified" datetime="2026-12-20">x</time></article>`, modified: "2026-12-20T00:00:00Z"},
		{name: "a theme that shows the update too", page: `<article><h1>T</h1><time class="entry-date published" datetime="2026-12-01">x</time>
			<time class="entry-date updated-date" datetime="2026-12-20">x</time></article>`, published: "2026-12-01T00:00:00Z"},
		{name: "the main post of a blog that has a smaller title", page: `<h1>Blog</h1><div class="hentry" itemprop="blogPost" itemscope
			itemtype="http://schema.org/BlogPosting"><h3>T</h3><abbr itemprop="datePublished" title="x">May 1, 2024</abbr></div>`,
			published: "2024-05-01T00:00:00Z"},
		{name: "Kadence with its microdata", page: `<html itemscope itemtype="https://schema.org/Blog"><article class="hentry"><h1>T</h1>
			<time class="entry-date published" datetime="2019-03-05" itemprop="datePublished">x</time>
			<time class="updated" datetime="2024-06-07" itemprop="dateModified">x</time></article></html>`,
			published: "2019-03-05T00:00:00Z", modified: "2024-06-07T00:00:00Z"},
		{name: "Kadence that shows only the update", page: `<article class="hentry"><h1>T</h1>
			<time class="entry-date published updated" datetime="2024-06-07" itemprop="dateModified">x</time></article>`, modified: "2024-06-07T00:00:00Z"},
		{name: "Kadence that shows both", page: `<article class="hentry"><h1>T</h1><time class="entry-date published" datetime="2019-03-05">x</time>
			<time class="entry-date published updated" datetime="2024-06-07" itemprop="dateModified">x</time></article>`,
			published: "2019-03-05T00:00:00Z", modified: "2024-06-07T00:00:00Z"},
		{name: "RDFa", page: `<article typeof="schema:Article"><h1>T</h1><span property="datePublished" content="2024-05-01">x</span>
			<span property="dateModified" content="2024-05-02">x</span></article>`, published: "2024-05-01T00:00:00Z", modified: "2024-05-02T00:00:00Z"},
		{name: "Virtue gives its last edit as the publication", url: "https://example.com/2008/06/21/post/", page: `<html itemscope
			itemtype="https://schema.org/WebPage"><article class="hentry" itemscope itemtype="https://schema.org/BlogPosting"><h1>T</h1>
			<div class="postmeta updated"><div class="postdate"><meta itemprop="datePublished" content="2020-11-18"></div></div>
			<meta itemprop="dateModified" content="2020-11-18"></article></html>`, published: "2008-06-21T00:00:00Z", modified: "2020-11-18T00:00:00Z"},
		{name: "Responsive marks the publication as a modification too", page: `<article class="hentry"><h1>T</h1><span itemprop="datePublished">
			<a href="/x"><time class="timestamp updated" datetime="2008-06-21" itemprop="dateModified">June 21, 2008</time></a></span></article>`,
			published: "2008-06-21T00:00:00Z"},
		{name: "Bones has the class of an update on the publication", page: `<article class="hentry"><h1>T</h1>
			<time class="updated entry-time" datetime="2019-03-05" itemprop="datePublished">x</time></article>`, published: "2019-03-05T00:00:00Z"},
		{name: "Roots has the class of an update on the publication", page: `<article class="hentry"><h1>T</h1>
			<time class="updated" datetime="2013-03-05T10:00:00+00:00" pubdate>x</time></article>`, published: "2013-03-05T10:00:00Z"},
		{name: "Enfold has the class of an update on the publication", page: `<article class="hentry"><h1>T</h1>
			<time class="minor-meta updated" itemprop="datePublished" datetime="2014-08-24T18:56:26+00:00">x</time>
			<span itemprop="dateModified">2014-09-17 20:30:14</span></article>`, published: "2014-08-24T18:56:26Z", modified: "2014-09-17T00:00:00Z"},
		{name: "Parabola's post with many tags", page: `<div class="post hentry ` + strings.Repeat("tag-something ", 30) + `"><h1>T</h1>
			<time class="published" datetime="2019-03-05">x</time></div>`, published: "2019-03-05T00:00:00Z"},
		{name: "a related post with many tags", url: "https://example.com/2019/03/05/post/", page: `<div class="hentry"><h1>T</h1>
			<div class="post hentry ` + strings.Repeat("tag-something ", 30) + `"><li itemprop="datePublished">June 1, 2026</li></div></div>`,
			published: "2019-03-05T00:00:00Z"},
		{name: "Hexo gives the time of the build as the modification", page: `<meta name="generator" content="Hexo 5.0.0">
			<meta property="article:published_time" content="2020-07-29T00:00:00.000Z">
			<meta property="article:modified_time" content="2026-12-02T17:59:05.197Z">`, published: "2020-07-29T00:00:00Z"},
		{name: "Jekyll gives a page without a date the time of the build", page: `<meta name="generator" content="Jekyll v4.4.1">
			<meta property="article:published_time" content="2026-10-13T11:44:21-07:00">
			<meta property="article:modified_time" content="2026-10-13T11:44:21-07:00">`},
		{name: "Hexo gives a page without a date the time of the build as both", url: "https://hexo.io/docs/", page: `<meta name="generator" content="Hexo 8.1.2">
			<meta property="article:published_time" content="2026-12-02T17:59:05.201Z">
			<meta property="article:modified_time" content="2026-12-02T17:59:05.197Z">`},
		{name: "Hexo gives a page without a date the time of the build, and the modification from git", page: `<meta name="generator" content="Hexo 7.3.0">
			<meta property="article:published_time" content="2026-10-03T09:35:27.675Z">
			<meta property="article:modified_time" content="2026-03-23T07:04:36.000Z">`},
		{name: "Hexo gives a page without a date the time of the build, and no modification", page: `<meta name="generator" content="Hexo 8.1.2">
			<meta property="article:published_time" content="2026-10-26T02:39:03.484Z">`},
		{name: "a post in Hexo that an editor dated, changed later", page: `<meta name="generator" content="Hexo 7.3.0">
			<meta property="article:published_time" content="2025-02-21T04:58:34.657Z">
			<meta property="article:modified_time" content="2025-02-21T06:18:15.754Z">`, published: "2025-02-21T04:58:34Z"},
		{name: "a post in Hexo whose modification is its own date", page: `<meta name="generator" content="Hexo 8.1.2">
			<meta property="article:published_time" content="2024-05-01T17:59:05.000Z">
			<meta property="article:modified_time" content="2024-05-01T17:59:05.000Z">`, published: "2024-05-01T17:59:05Z"},
		{name: "a page of Jekyll built on the day of a post it links", page: `<meta name="generator" content="Jekyll v4.4.1">
			<meta property="article:published_time" content="2026-12-14T20:56:45-05:00"><aside><time datetime="2026-12-14T09:00:00-05:00">x</time></aside>`},
		{name: "Jekyll with the time of the build in the copyright of the site", page: `<meta name="generator" content="Jekyll v3.9.5">
			<meta property="article:published_time" content="2024-02-27T11:13:46+00:00"><article><h1>T</h1></article>
			<footer>© <time datetime="2024-02-27T11:13:46+00:00">2024</time></footer>`},
		{name: "a post in Jekyll that shows its day in the footer of the article", page: `<meta name="generator" content="Jekyll v3.9.5">
			<meta property="article:published_time" content="2024-02-27T11:13:46+00:00"><article><h1>T</h1>
			<footer><time datetime="2024-02-27T11:13:46+00:00">x</time></footer></article>`, published: "2024-02-27T11:13:46Z"},
		{name: "a post in Jekyll with the theme Chirpy", page: `<meta name="generator" content="Jekyll v4.3.4">
			<meta property="article:published_time" content="2019-08-09T20:55:00+08:00">
			<meta property="article:modified_time" content="2026-03-14T18:57:52+08:00"><article><h1>T</h1><time data-ts="1565355300">Aug 9, 2019</time></article>`,
			published: "2019-08-09T20:55:00+08:00", modified: "2026-03-14T18:57:52+08:00"},
		{name: "a post in Jekyll with its day in the address", url: "https://jekyllrb.com/news/2024/09/16/jekyll-4-3-4-released/",
			page: `<meta name="generator" content="Jekyll v4.4.1"><meta property="article:published_time" content="2024-09-16T09:04:22-07:00">
			<meta property="article:modified_time" content="2024-09-16T09:04:22-07:00">`,
			published: "2024-09-16T09:04:22-07:00", modified: "2024-09-16T09:04:22-07:00"},
		{name: "a post in Jekyll that shows its day", page: `<meta name="generator" content="Jekyll v3.10.0">
			<meta property="article:published_time" content="2026-11-22T15:00:00+00:00"><time datetime="2026-11-22T15:00:00+00:00">Nov 22</time>`,
			published: "2026-11-22T15:00:00Z"},
		{name: "a post in Jekyll with the day of its file", page: `<meta name="generator" content="Jekyll v3.10.0">
			<meta property="article:published_time" content="2026-12-14T00:00:00+00:00">`, published: "2026-12-14T00:00:00Z"},
		{name: "a modification long before the publication", page: `<meta property="article:published_time" content="2026-12-14T20:56:45-05:00">
			<meta property="article:modified_time" content="2021-06-07T08:48:05-04:00">`},
		{name: "Sage has the class of an update on the publication",
			page: `<article class="hentry"><h1>T</h1><time class="updated" datetime="2019-03-05T10:00:00+00:00">x</time></article>`},
		{name: "the usual pair of a WordPress theme", page: `<article class="hentry"><h1>T</h1><time class="entry-date published" datetime="2019-03-05">x</time>
			<time class="updated" datetime="2024-06-07">x</time></article>`, published: "2019-03-05T00:00:00Z", modified: "2024-06-07T00:00:00Z"},
		{name: "Newspaper has the publication with the class of an update", page: `<article itemscope itemtype="http://schema.org/Article"><h1>T</h1>
			<time class="entry-date updated td-module-date" datetime="2016-05-01">x</time>
			<meta itemprop="datePublished" content="2016-05-01"><meta itemprop="dateModified" content="2016-08-02"></article>`,
			published: "2016-05-01T00:00:00Z", modified: "2016-08-02T00:00:00Z"},
		{name: "a list of recent posts beside the article", url: "https://example.com/2019/11/05/t/",
			page:      `<article class="hentry"><h1>T</h1></article><div id="sidebar"><li><time class="published" datetime="2026-12-28">x</time></li></div>`,
			published: "2019-11-05T00:00:00Z"},
		{name: "a list of recent posts on a page without an article element", page: `<h1>T</h1>
			<div id="sidebar"><li><time class="published" datetime="2026-12-28">x</time></li></div>`},
		{name: "a list of recent posts does not hide the article's date", page: `<article class="hentry"><h1>T</h1>
			<time class="entry-date published" datetime="2019-11-05">x</time></article>
			<section><time class="published" datetime="2026-12-28">x</time></section>`, published: "2019-11-05T00:00:00Z"},
		{name: "microdata beside the article element", page: `<div itemscope itemtype="https://schema.org/BlogPosting">
			<meta itemprop="datePublished" content="2019-11-05"><article><h1>T</h1></article></div>`, published: "2019-11-05T00:00:00Z"},
		{name: "an article that is a review", page: `<article itemscope itemtype="https://schema.org/Review"><h1>T</h1>
			<time itemprop="datePublished" datetime="2024-05-01">x</time></article>`, published: "2024-05-01T00:00:00Z"},
		{name: "a list of articles with titles states many days", page: `<article><h1>A</h1><time class="published" datetime="2024-05-01">x</time></article>
			<article><h1>B</h1><time class="published" datetime="2024-05-02">x</time></article>`},
		{name: "modified before published", page: `<meta property="article:published_time" content="2026-12-25T17:00:00+00:00">
			<meta property="article:modified_time" content="2026-12-24T20:09:48+00:00">`, published: "2026-12-25T17:00:00Z"},
		{name: "modified alone", page: `<meta property="article:modified_time" content="2026-12-24T20:09:48+00:00">`, modified: "2026-12-24T20:09:48Z"},
		{name: "a date in the future", page: `<meta property="article:published_time" content="2027-01-15">`},
		{name: "a future date goes on to the next source", url: "https://example.com/2026/12/20/x",
			page: `<meta property="article:published_time" content="2036-12-20">`, published: "2026-12-20T00:00:00Z"},
		{name: "today where the day has begun already", page: `<meta property="article:published_time" content="2026-12-30">`,
			published: "2026-12-30T00:00:00Z"},
		{name: "a time in the future", page: `<meta property="article:published_time" content="2026-12-29T13:00:00Z">`},
		{name: "a time ahead of this server's clock", page: `<meta property="article:published_time" content="2026-12-29T12:02:00Z">`,
			published: "2026-12-29T12:02:00Z"},
		{name: "an offset there is not keeps the day", page: `<meta property="article:published_time" content="2024-07-29T10:00:00+24:00">
			<meta property="article:modified_time" content="2024-07-30T10:00:00-24:00">`,
			published: "2024-07-29T00:00:00Z", modified: "2024-07-30T00:00:00Z"},
		{name: "a zone by its letters keeps the day", page: `<meta property="article:published_time" content="Mon, 29 Jul 2024 23:30:00 PDT">
			<meta property="article:modified_time" content="Tue, 30 Jul 2024 23:30:00 GMT">`,
			published: "2024-07-29T00:00:00Z", modified: "2024-07-30T23:30:00Z"},
		{name: "a date not set, in local time", page: `<time itemprop="datePublished">December 31, 1969</time>
			<meta property="article:modified_time" content="1970-01-01T00:00:00+01:00">`},
		{name: "placeholders", page: `<meta property="article:published_time" content="0001-01-01T00:00:00Z">
			<meta property="article:modified_time" content="1970-01-01T00:00:00Z">`},
		{name: "an old text", page: `<meta property="article:published_time" content="1945-07-01T12:00:00Z">`, published: "1945-07-01T12:00:00Z"},
		{name: "digits that name two days", page: `<meta property="article:published_time" content="03/04/2024">`},
		{name: "a year alone", page: `<meta property="article:published_time" content="2024">`},
		{name: "a time in a form not known keeps the day", page: `<meta property="article:published_time" content="2026-12-25 09:00:00 -0500 -0500">`,
			published: "2026-12-25T00:00:00Z"},
		{name: "a page that states nothing", page: `<p>© 2025. Read on 1 May 2024.</p>`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			doc, err := goquery.NewDocumentFromReader(strings.NewReader("<html><body>" + tt.page + "</body></html>"))
			require.NoError(t, err)
			if tt.url == "" {
				tt.url = "https://example.com/post"
			}
			u, err := url.Parse(tt.url)
			require.NoError(t, err)
			published, modified := pageDates(doc, u, now)
			assert.Equal(t, tt.published, dateString(published), "published")
			assert.Equal(t, tt.modified, dateString(modified), "modified")
		})
	}
}

func TestPageDates_HostilePage(t *testing.T) {
	const depth = 400
	tests := []struct {
		name, page string
	}{
		{name: "marks around a long text",
			page: `<h1>T</h1>` + strings.Repeat(`<div class="dt-published">`, depth) + strings.Repeat("text ", 40_000) + strings.Repeat("</div>", depth)},
		{name: "lists in lists", page: `<script type="application/ld+json">` + strings.Repeat("[", 9000) + "{}" + strings.Repeat(",{}", 50_000) +
			strings.Repeat("]", 9000) + `</script>`},
		{name: "a long type of many marks", page: `<div itemscope itemtype="` + strings.Repeat("x ", 20_000) + `"><h1>T</h1>` +
			strings.Repeat(`<a itemprop=datePublished></a>`, 1000)},
		{name: "a long type repeated by the parser", page: `<h1>T</h1><p><b itemtype="` + strings.Repeat("a", 60_000) + `">` + strings.Repeat("x<p>", 15_000)},
		{name: "a long value repeated by the parser", page: `<h1>T</h1><p><b itemprop="datePublished" datetime="` + strings.Repeat("\u00a0", 100_000) + `">` +
			strings.Repeat("x<p>", 10_000)},
		{name: "scripts in scripts", page: `<svg>` + strings.Repeat(`<script type="application/ld+json">`, depth) + "[{}" + strings.Repeat(",{}", 10_000) + "]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			doc, err := goquery.NewDocumentFromReader(strings.NewReader(tt.page))
			require.NoError(t, err)
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			start := time.Now()
			published, _ := pageDates(doc, &url.URL{Path: "/post"}, time.Now())
			runtime.ReadMemStats(&after)
			assert.Empty(t, dateString(published))
			assert.Less(t, time.Since(start), 2*time.Second)
			assert.Less(t, (after.TotalAlloc-before.TotalAlloc)>>20, uint64(64), "MiB allocated")
		})
	}
}

func dateString(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(time.RFC3339)
}

func TestExtractHTMLDates(t *testing.T) {
	article := "<article><h1>T</h1><p>" + strings.Repeat("Some text of the article. ", 30) + "</p></article>"
	siteFile := func(name string) string {
		data, err := os.ReadFile("testdata/sites/" + name)
		require.NoError(t, err)
		return string(data)
	}
	tests := []struct {
		name, url, body string
		want            map[string]any
	}{
		{name: "both dates", url: "https://example.com/post", body: `<html><head>
			<meta property="article:published_time" content="2024-02-02T10:00:00+01:00">
			<meta property="article:modified_time" content="2024-02-05T10:00:00+01:00"></head><body>` + article + `</body></html>`,
			want: map[string]any{"date_published": "2024-02-02T10:00:00+01:00", "date_modified": "2024-02-05T10:00:00+01:00"}},
		{name: "no dates, no fields", url: "https://example.com/post", body: `<html><body>` + article + `</body></html>`, want: map[string]any{}},
		{name: "Reddit", url: "https://www.reddit.com/r/testsub/comments/abc123/x/", body: siteFile("reddit/post.html"),
			want: map[string]any{"date_published": "2026-05-31T14:31:56Z"}},
		{name: "Hacker News", url: "https://news.ycombinator.com/item?id=100", body: siteFile("hackernews/item.html"),
			want: map[string]any{"date_published": "2026-11-01T09:00:00Z"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := UReadability{TimeOut: time.Second, SnippetSize: 200}
			res, err := f.ExtractHTML(t.Context(), tt.url, tt.body)
			require.NoError(t, err)
			data, err := json.Marshal(res)
			require.NoError(t, err)
			var answer map[string]any
			require.NoError(t, json.Unmarshal(data, &answer))
			got := map[string]any{}
			for _, key := range []string{"date_published", "date_modified"} {
				if v, ok := answer[key]; ok {
					got[key] = v
				}
			}
			assert.Equal(t, tt.want, got)
		})
	}
}
