package extractor

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ukeeper/ukeeper-readability/datastore"
)

func extractedDocument(t *testing.T, body string, rule *datastore.Rule) *goquery.Document {
	t.Helper()
	_, rich := new(UReadability).getContent(context.Background(), body, "https://example.org/article", rule)
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(rich))
	require.NoError(t, err)
	return doc
}

func TestDigestLinkedTitles(t *testing.T) {
	item := `<li><div><a href="/paper">Research paper</a></div>
 <div>This report follows five coastal cities over a period of ten years, with detailed results in the appendix.</div></li>`
	nav := `<nav><ul><li><div><a href="/menu">Menu entry</a></div><p>This link opens the news section of the website.</p></li></ul></nav>`
	signup := `<div><h4>Subscribe for updates</h4><form id="subscribe"><input type="email"></form><p>Enter your address here.</p></div>`
	doc := extractedDocument(t, `<article><h1>Research digest</h1><p>Here are the findings from this month's reports.</p><ul>`+strings.Repeat(item, 12)+`</ul>`+signup+`</article>`+nav, nil)
	require.Equal(t, 12, doc.Find("li a[href$='/paper']").Length())
	doc.Find("li a").Each(func(_ int, a *goquery.Selection) { assert.Contains(t, a.Closest("li").Text(), "five coastal cities") })
	assert.Empty(t, doc.Find("a[href$='/menu']").Nodes)
	assert.NotContains(t, doc.Text(), "Enter your address here.")
}

func TestResponsiveArticleVariants(t *testing.T) {
	const links = `<a href="#one">One</a> <a href="#two">Two</a>`
	const quote = `<p>A quotation from an interview.</p><img alt="Interviewee" src="photo.jpg">`
	const card = `<article><h3>Third report</h3><a href="/report">Read our latest findings</a></article>`
	body := `<main><article><h1>A report</h1>
 <nav aria-label="Contents"><button>One</button>` + links + `</nav><nav aria-label="Contents">` + links + `</nav>
 <nav aria-label="Contents"><p>Notes about the organisation of this report</p>` + links + `</nav>
 <nav aria-label="Sources"><a href="/one">One</a><a href="/two">Two</a></nav>
 <div><svg class="chart-wide" aria-label="Population" viewBox="0 0 640 100"></svg><svg class="chart-narrow" aria-label="Population" viewBox="0 0 320 100"></svg></div>
 <div><svg class="wide" aria-label="First"></svg><svg class="narrow" aria-label="Second"></svg></div>
 <div><svg class="wide" aria-label="Study"><text>2025</text></svg><svg class="narrow" aria-label="Study"><text>2026</text></svg></div>
 <picture class="dark-mode-alternative"><img src="night.jpg" alt="Map"></picture><picture class="light-mode"><img src="day.jpg" alt="Map"></picture>
 <div><img class="light-mode" src="left.jpg" alt="Left"><img class="dark-mode" src="right.jpg" alt="Right"></div>
 <div class="--light"><img src="plain.png"></div><div class="--dark"><img src="inverse.png"></div>
 <div class="--light">Caption<img src="other.png"></div><div class="--dark"><img src="other-dark.png"></div>
 <div class="md:hidden">` + quote + `</div><div class="hidden md:block">` + quote + `</div>
 <section aria-roledescription="carousel">` + card + `</section><div>` + card + `</div>
 <section aria-roledescription="carousel">` + card + `</section><div>` + card + `<p>Additional information</p></div>
 </article></main>`
	doc := extractedDocument(t, body, &datastore.Rule{Content: "main"})
	assert.Equal(t, 2, doc.Find("nav[aria-label=Contents]").Length())
	assert.Contains(t, doc.Text(), "Notes about the organisation")
	assert.Equal(t, 2, doc.Find("nav[aria-label=Sources] a").Length())
	assert.Equal(t, 1, doc.Find("svg[aria-label=Population]").Length())
	assert.Equal(t, 2, doc.Find("svg[aria-label=Study]").Length())
	assert.Equal(t, "0 0 320 100", doc.Find("svg[aria-label=Population]").AttrOr("viewBox", ""))
	assert.Equal(t, 2, doc.Find("svg[aria-label=First], svg[aria-label=Second]").Length())
	assert.Empty(t, doc.Find("img[src='night.jpg'],img[src='inverse.png']").Nodes)
	assert.Equal(t, 6, doc.Find("img[src='day.jpg'],img[src='left.jpg'],img[src='right.jpg'],img[src='plain.png'],img[src='other.png'],img[src='other-dark.png']").Length())
	assert.Equal(t, 1, strings.Count(doc.Text(), "A quotation from an interview."))
	assert.Equal(t, 3, strings.Count(doc.Text(), "Third report"))
	assert.Contains(t, doc.Text(), "Additional information")
}

func TestGeneralParserThemePair(t *testing.T) {
	words := strings.Repeat("Here is a detailed paragraph that provides enough text to identify the article. ", 8)
	doc := extractedDocument(t, "<main><article><h1>Study</h1><p>"+words+`</p><figure><picture class="light-mode"><img src="/day.jpg" alt="Map"></picture><picture class="dark-mode"><img src="/night.jpg" alt="Map"></picture><figcaption>Map</figcaption></figure></article></main>`, nil)
	require.Equal(t, 1, doc.Find("img[src$='/day.jpg']").Length())
	assert.Empty(t, doc.Find("img[src$='/night.jpg']").Nodes)
	assert.Empty(t, doc.Find("[data-ukeeper-variant]").Nodes)
}

func TestDigestTitleBoundaries(t *testing.T) {
	const body = `<article><div><a href="/news">A linked title</a></div><p>雨。</p></article>
 <ul><li><div><a href="/one">One</a></div><div><a href="/two">Two</a></div></li>
 <li><div><a href="/one">One</a> and <a href="/two">Two</a></div><p>More information.</p></li></ul>
 <nav><ul><li><div><a href="/menu">More pages</a></div><p>Choose your destination.</p></li></ul></nav>`
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(body))
	require.NoError(t, err)
	keepDigestTitles(doc.Selection)
	assert.Equal(t, 1, doc.Find("article > p > a").Length())
	assert.Equal(t, 3, doc.Find("li > div:first-child").Length())
}

func TestResponsiveTwins(t *testing.T) {
	card := func(class string) string {
		return `<a class="card ` + class + `" href="/other"><img src="/cover.jpg"><h3>Other story</h3><p>Its lead text</p></a>`
	}
	pairs := func(body string) []mediaPair {
		doc, err := goquery.NewDocumentFromReader(strings.NewReader("<html><body>" + body + "</body></html>"))
		require.NoError(t, err)
		return responsiveTwins(doc.Selection)
	}
	got := pairs(card("desktop") + " " + card("mobile"))
	require.Len(t, got, 1, "a card made for two screens")
	assert.True(t, got[0].preferred.HasClass("desktop"), "the first copy is preferred")
	assert.Empty(t, pairs(card("x")+card("x")), "a block repeated with the same class is the page's own")
	assert.Empty(t, pairs(card("desktop")+"<p>between</p>"+card("mobile")), "blocks with something between them")
	assert.Empty(t, pairs(card("desktop")+strings.Replace(card("mobile"), "/other", "/elsewhere", 1)), "a block linking elsewhere")
	chart := func(class string) string {
		return `<svg class="` + class + `" aria-label="Pairs"><text>Pairs 120</text></svg>`
	}
	assert.Empty(t, pairs(chart("fig wide")+chart("fig narrow")), "charts are left to mediaAlternatives")

	figure := func(class, media string) string {
		return `<figure class="shot ` + class + `">` + media + `<figcaption>Video courtesy of NASA</figcaption></figure>`
	}
	for name, media := range map[string][2]string{
		"embeds":       {`<iframe src="https://example.com/embed/one"></iframe>`, `<iframe src="https://example.com/embed/two"></iframe>`},
		"lazy images":  {`<img src="/blank.gif" data-src="/one.jpg">`, `<img src="/blank.gif" data-src="/two.jpg">`},
		"srcset only":  {`<img srcset="/one.jpg 1x">`, `<img srcset="/two.jpg 1x">`},
		"videos":       {`<video src="/one.mp4"></video>`, `<video src="/two.mp4"></video>`},
		"poster frame": {`<video src="/v.mp4" poster="/one.jpg"></video>`, `<video src="/v.mp4" poster="/two.jpg"></video>`},
	} {
		assert.Empty(t, pairs(figure("desktop", media[0])+figure("mobile", media[1])), "blocks with different %s", name)
	}
	line := `And miles to go before I sleep, and miles to go.`
	assert.Empty(t, pairs(`<p class="line">`+line+`</p><p class="line last">`+line+`</p>`),
		"a refrain whose classes differ by something other than a screen size")
	assert.Empty(t, pairs("<pre class=\"code desktop\">if a:\n    run(b, c)</pre><pre class=\"code mobile\">if a:\nrun(b, c)</pre>"),
		"listings that differ in indentation")
	three := pairs(card("desktop") + card("tablet") + card("mobile"))
	require.Len(t, three, 2, "three copies of one card")
	assert.True(t, three[0].preferred.HasClass("desktop"))
	assert.True(t, three[1].preferred.HasClass("desktop"), "the third copy pairs with the first")
}

func TestTOCPairs(t *testing.T) {
	inner := `<nav aria-label="Contents"><a href="#one">One</a><a href="#two">Two</a></nav>`
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(`<html><body><article><nav aria-label="Contents">` + inner +
		`</nav></article></body></html>`))
	require.NoError(t, err)
	assert.Empty(t, tocPairs(doc.Selection), "a contents list inside another is not its copy")
}

func TestGetContentResponsiveTwins(t *testing.T) {
	text := strings.Repeat("Words of the article, with commas, many of them. ", 10)
	bio := func(class string) string {
		return `<div class="` + class + `"><h2>About the author</h2><p>She grew up in Chepstow and wrote seven books ` +
			`about a school, with commas, many of them.</p></div>`
	}
	lr := UReadability{TimeOut: 30 * time.Second, SnippetSize: 200}
	page := `<html><body><article><p>` + text + `</p>` + bio("bio desktop") + bio("bio mobile") + `<p>` + text +
		`</p></article></body></html>`
	_, rich := lr.getContent(context.Background(), page, "http://example.com/p", nil)
	assert.Equal(t, 1, strings.Count(rich, "She grew up"), "one copy of a block made for two screens")
	assert.NotContains(t, rich, variantAttribute)
	page = `<html><body><article><p>` + text + `</p>` + bio("bio sidebar-desktop") + bio("bio mobile") + `<p>` + text +
		`</p></article></body></html>`
	_, rich = lr.getContent(context.Background(), page, "http://example.com/p", nil)
	assert.Equal(t, 1, strings.Count(rich, "She grew up"), "the second copy stays when readeck drops the first")

	card := func(class, picture string) string {
		return `<div class="card ` + class + `">` + picture + `<p>The story of the town and its mayor, with commas, many.</p></div>`
	}
	page = `<html><body><article><p>` + text + `</p>` +
		card("card--desktop", `<div class="related-thumb"><img src="/pic.jpg" alt="pic"></div>`) +
		card("card--mobile", `<img src="/pic.jpg" alt="pic">`) + `<p>` + text + `</p></article></body></html>`
	_, rich = lr.getContent(context.Background(), page, "http://example.com/p", nil)
	assert.Equal(t, 1, strings.Count(rich, "/pic.jpg"), "the second copy stays when readeck strips what the first held")

	contents := `<nav aria-label="Contents"><ul><li><a href="#one">One</a></li><li><a href="#two">Two</a></li></ul></nav>`
	page = `<html><body><article><p>` + text + `</p>` + contents + `<p>` + text + `</p><aside class="sidebar">` + contents +
		`</aside><h2 id="one">One</h2><p>` + text + `</p><h2 id="two">Two</h2><p>` + text + `</p></article></body></html>`
	_, rich = lr.getContent(context.Background(), page, "http://example.com/p", nil)
	assert.Equal(t, 1, strings.Count(rich, `href="#one"`), "one contents list when readeck drops the sidebar copy")
}

func TestGetContentCarouselWithHiddenSlides(t *testing.T) {
	text := strings.Repeat("Words of the article, with commas, many of them. ", 10)
	cardOne := `<article><h3>First model</h3><p>The small one, for phones, with commas.</p></article>`
	cardTwo := `<article><h3>Second model</h3><p>The large one, for servers, with commas.</p></article>`
	page := `<html><body><main><p>` + text + `</p><div aria-roledescription="carousel"><div style="display:none">` + cardOne +
		`</div><div>` + cardTwo + `</div></div><div class="grid">` + cardOne + cardTwo + `</div><p>` + text +
		`</p></main></body></html>`
	lr := UReadability{TimeOut: 30 * time.Second, SnippetSize: 200}
	_, rich := lr.getContent(context.Background(), page, "http://example.com/p", nil)
	assert.Contains(t, rich, "First model", "the grid stays when readeck drops a hidden slide of the carousel")
}

func TestVariantPairsDoNotConflict(t *testing.T) {
	links := `<a href="#one">First section of it</a><a href="#two">Second section of it</a>`
	nav := func(class string) string {
		return `<nav aria-label="Contents" class="toc ` + class + `">` + links + `</nav>`
	}
	wrapped := func(class string) string {
		return `<div class="toc ` + class + `"><nav aria-label="Contents">` + links + `</nav></div>`
	}
	text := strings.Repeat("Words of the article, with commas, many of them. ", 10)
	lr := UReadability{TimeOut: 30 * time.Second, SnippetSize: 200}
	for name, lists := range map[string]string{
		"twin navs":         nav("toc--desktop") + nav("toc--mobile"),
		"navs in twin divs": wrapped("toc--desktop") + wrapped("toc--mobile"),
		"tailwind wrappers": wrapped("hidden lg:block") + wrapped("lg:hidden"),
	} {
		page := `<html><body><main><article><p>` + text + `</p>` + lists + `<h2 id="one">One</h2><p>` + text +
			`</p><h2 id="two">Two</h2><p>` + text + `</p></article></main></body></html>`
		rule, err := extractWithSelector(page, "main", nil)
		require.NoError(t, err)
		assert.Equal(t, 1, strings.Count(rule, `href="#one"`), "%s: one contents list through a rule", name)
		_, rich := lr.getContent(context.Background(), page, "http://example.com/p", nil)
		assert.Equal(t, 1, strings.Count(rich, `href="#one"`), "%s: one contents list through readeck", name)
	}
}

func TestCollapseVariantsKeepsHiddenCopies(t *testing.T) {
	cardOne := `<article><h3>First model</h3><p>The small one, for phones, with commas.</p></article>`
	cardTwo := `<article><h3>Second model</h3><p>The large one, for servers, with commas.</p></article>`
	page := `<html><body><main><div aria-roledescription="carousel"><div style="display:none">` + cardOne +
		`</div><div>` + cardTwo + `</div></div><div class="grid">` + cardOne + cardTwo + `</div></main></body></html>`
	got, err := extractWithSelector(page, "main", nil)
	require.NoError(t, err)
	assert.Contains(t, got, `<div class="grid"><article><h3>First model</h3>`, "the visible grid stays when the carousel hides a card")

	bio := func(class, attrs string) string {
		return `<div class="bio ` + class + `"` + attrs + `><p>She grew up in Chepstow and wrote seven books.</p></div>`
	}
	links := `<a href="#one">First section of it</a><a href="#two">Second section of it</a>`
	for name, tc := range map[string]struct{ body, visible string }{
		"hidden carousel": {body: `<div aria-roledescription="carousel" hidden>` + cardOne + `</div><div class="grid">` + cardOne + `</div>`,
			visible: `<div class="grid">`},
		"spaced style": {body: `<div aria-roledescription="carousel"><div style="display : none">` + cardOne + `</div></div>` +
			`<div class="grid">` + cardOne + `</div>`, visible: `<div class="grid">`},
		"hidden first copy": {body: bio("desktop", ` hidden`) + bio("mobile", ""), visible: `class="bio mobile"`},
		"toc in a hidden drawer": {body: `<article><nav aria-label="Contents">` + links + `</nav><div class="drawer" hidden>` +
			`<nav aria-label="Contents">` + links + `</nav></div></article>`, visible: `<article><nav`},
		"toc in a closed dialog": {body: `<article><nav aria-label="Contents">` + links + `</nav><dialog class="drawer">` +
			`<nav aria-label="Contents">` + links + `</nav></dialog></article>`, visible: `<article><nav`},
		"toc in closed details": {body: `<article><nav aria-label="Contents">` + links + `</nav><details><summary>Contents</summary>` +
			`<nav aria-label="Contents">` + links + `</nav></details></article>`, visible: `<article><nav`},
		"toc in a popover": {body: `<article><nav aria-label="Contents">` + links + `</nav><div class="drawer" popover>` +
			`<nav aria-label="Contents">` + links + `</nav></div></article>`, visible: `<article><nav`},
	} {
		got, err := extractWithSelector(`<html><body><main>`+tc.body+`</main></body></html>`, "main", nil)
		require.NoError(t, err)
		assert.Contains(t, got, tc.visible, "%s: the copy the page shows stays", name)
	}
	got, err = extractWithSelector(`<html><body><main><article><nav aria-label="Contents"><h2>In this article</h2>`+
		`<span style="display:none">Close menu</span>`+links+`</nav><p>Words.</p><nav aria-label="Contents">`+links+
		`</nav></article></main></body></html>`, "main", nil)
	require.NoError(t, err)
	assert.Contains(t, got, "In this article", "a heading only the partly hidden copy holds stays")
	icon := `<span aria-hidden="true">›</span>`
	got, err = extractWithSelector(`<html><body><main><article><nav aria-label="Contents"><a href="#one">One`+icon+
		`</a><a href="#two">Two`+icon+`</a></nav><p>Words.</p><nav aria-label="Contents"><a href="#one">One`+icon+
		`</a><a href="#two">Two`+icon+`</a></nav></article></main></body></html>`, "main", nil)
	require.NoError(t, err)
	assert.Equal(t, 1, strings.Count(got, `href="#one"`), "an icon hidden from screen readers does not keep both copies")
}

func TestGetContentThreeScreenCopies(t *testing.T) {
	text := strings.Repeat("Words of the article, with commas, many of them. ", 10)
	bio := func(class string) string {
		return `<div class="bio ` + class + `"><h2>About the author</h2><p>She grew up in Chepstow and wrote seven books ` +
			`about a school, with commas, many of them.</p></div>`
	}
	page := `<html><body><article><p>` + text + `</p>` + bio("desktop") + bio("tablet") + bio("mobile") + `<p>` + text +
		`</p></article></body></html>`
	lr := UReadability{TimeOut: 30 * time.Second, SnippetSize: 200}
	_, rich := lr.getContent(context.Background(), page, "http://example.com/p", nil)
	assert.Equal(t, 1, strings.Count(rich, "She grew up"), "one of three copies made for three screens")
}

func TestVariantPairsGuards(t *testing.T) {
	pairs := func(body string) []mediaPair {
		doc, err := goquery.NewDocumentFromReader(strings.NewReader("<html><body><main>" + body + "</main></body></html>"))
		require.NoError(t, err)
		return variantPairs(doc.Selection)
	}
	figure := func(class, path string) string {
		return `<figure class="plot ` + class + `"><svg viewBox="0 0 10 10"><path d="` + path + `"/></svg>` +
			`<figcaption>Monthly rainfall in the valley</figcaption></figure>`
	}
	assert.Empty(t, pairs(figure("desktop", "M0 0L10 10")+figure("mobile", "M0 10L10 0")), "figures with different drawings")
	card := `<article><h3>Annual report</h3><p>All the numbers, with commas.</p></article>`
	assert.Empty(t, pairs(`<div aria-roledescription="carousel">`+card+`</div><a href="/report">`+card+`</a>`),
		"a grid that is itself a link")
	chart := func(class, point string) string {
		return `<svg class="` + class + `" aria-label="Rainfall"><text>Rainfall 120</text>` + point + `</svg>`
	}
	assert.Empty(t, pairs(chart("fig-wide", `<a href="/source"><circle r="1"/></a>`)+chart("fig-narrow", `<circle r="1"/>`)),
		"charts whose links differ")
	line := `And miles to go before I sleep, and miles to go.`
	for _, class := range []string{"line last:italic", "line text-lg", "line small", "line tracking-wide", "line shadow-md",
		"line mb-4 md:mb-6", "line md:text-lg"} {
		assert.Empty(t, pairs(`<p class="line">`+line+`</p><p class="`+class+`">`+line+`</p>`),
			"a repeated line with class %q, which names no screen", class)
	}
	for _, classes := range [][2]string{{"x md:hidden", "x hidden md:block"}, {"d-none d-md-block", "d-md-none"},
		{"card--desktop", "card--mobile"}, {"desktop-container", "mobile-container"}} {
		assert.Len(t, pairs(`<p class="`+classes[0]+`">`+line+`</p><p class="`+classes[1]+`">`+line+`</p>`), 1,
			"copies for two screens: %v", classes)
	}
	frame := func(class, doc string) string {
		return `<figure class="` + class + `"><iframe srcdoc="` + doc + `"></iframe><figcaption>The interactive chart of rainfall</figcaption></figure>`
	}
	assert.Empty(t, pairs(frame("desktop", "&lt;p&gt;one&lt;/p&gt;")+frame("mobile", "&lt;p&gt;two&lt;/p&gt;")),
		"figures whose iframe documents differ")
	mapChart := func(class, picture string) string {
		return `<svg class="` + class + `" aria-label="Map"><text>Survey area</text>` + picture + `</svg>`
	}
	assert.Empty(t, pairs(mapChart("map-wide", `<image href="/survey.jpg" width="100" height="100"/>`)+mapChart("map-narrow", "")),
		"charts whose pictures differ")
	object := `<object type="image/svg+xml" data="/floor-plan.svg"></object>`
	assert.Empty(t, pairs(`<div aria-roledescription="carousel">`+card+`</div><div>`+card+object+`</div>`),
		"a grid that holds an object besides the cards")
}

func TestGetContentKeepsListShownOverPopover(t *testing.T) {
	text := strings.Repeat("Words of the article, with commas, many of them. ", 10)
	links := `<a href="#one">First section of it</a><a href="#two">Second section of it</a>`
	lr := UReadability{TimeOut: 30 * time.Second, SnippetSize: 200}
	for name, wrap := range map[string][2]string{"popover": {`<div class="drawer" popover>`, `</div>`},
		"template": {`<template>`, `</template>`}} {
		page := `<html><body><article><nav aria-label="Contents">` + links + `</nav><p>` + text + `</p><p>` + text + `</p>` +
			wrap[0] + `<nav aria-label="Contents">` + links + `</nav>` + wrap[1] + `</article></body></html>`
		_, rich := lr.getContent(context.Background(), page, "http://example.com/p", nil)
		first := strings.Index(rich, "First section of it")
		require.GreaterOrEqual(t, first, 0, name)
		assert.Less(t, first, strings.Index(rich, "Words of the article"), "%s: the list the page shows stays", name)
	}
}

func TestResponsiveTwinsSkipsTableCells(t *testing.T) {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(`<html><body><table><tr><td class="px-3">Not yet available</td>` +
		`<td class="px-3 md:table-cell d-none d-md-table-cell">Not yet available</td><td>12 June</td></tr></table></body></html>`))
	require.NoError(t, err)
	assert.Empty(t, responsiveTwins(doc.Selection), "a cell removed would shift its row")
	doc, err = goquery.NewDocumentFromReader(strings.NewReader(`<html><body><div role="row"><div role="cell" class="value">` +
		`Not yet available</div><div role="cell" class="value max-md:hidden">Not yet available</div><div role="cell">12 June</div>` +
		`</div></body></html>`))
	require.NoError(t, err)
	assert.Empty(t, responsiveTwins(doc.Selection), "an ARIA cell removed would shift its row")
}

func TestVariantPairsBlocksBeforeTheirPictures(t *testing.T) {
	card := `<article><picture class="image light-mode"><img src="/light.png" alt="Model"></picture>` +
		`<picture class="image dark-mode"><img src="/dark.png" alt="Model"></picture><h3>Maximum efficiency</h3>` +
		`<p>A new level of intelligence for mobile devices.</p></article>`
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(`<html><body><main><section aria-roledescription="carousel">` +
		card + `</section><div class="grid">` + card + `</div></main></body></html>`))
	require.NoError(t, err)
	pairs := variantPairs(doc.Selection)
	require.NotEmpty(t, pairs)
	assert.True(t, pairs[0].alternate.HasClass("grid"), "the grid repeating the carousel is paired although its cards hold theme pairs")
}

func TestVariantPairsKeepTheShownOfTwoIdenticalCopies(t *testing.T) {
	links := `<a href="#one">First section of it</a><a href="#two">Second section of it</a>`
	page := `<html><body><main><article><nav aria-label="Contents">` + links + `</nav><p>Words.</p><details><summary>Contents` +
		`</summary><nav aria-label="Contents">` + links + `</nav></details></article></main></body></html>`
	got, err := extractWithSelector(page, "main", nil)
	require.NoError(t, err)
	assert.Equal(t, 1, strings.Count(got, `href="#one"`), "one contents list")
	assert.Contains(t, got, `<article><nav`, "the list the page shows")
}

func TestGetContentTwinsReducedAlike(t *testing.T) {
	text := strings.Repeat("Words of the article, with commas, many of them. ", 10)
	bio := func(class string) string {
		return `<div class="bio ` + class + `"><h2>About the author</h2><p>She grew up in Chepstow and wrote seven books ` +
			`about a school, with commas, many of them.</p><button>Follow her</button></div>`
	}
	page := `<html><body><article><p>` + text + `</p>` + bio("desktop") + bio("mobile") + `<p>` + text +
		`</p></article></body></html>`
	lr := UReadability{TimeOut: 30 * time.Second, SnippetSize: 200}
	_, rich := lr.getContent(context.Background(), page, "http://example.com/p", nil)
	assert.Equal(t, 1, strings.Count(rich, "She grew up"), "one copy when readeck drops the button from both")

	card := `<article><h3>Maximum efficiency</h3><p>A new level of intelligence for mobile devices, with commas.</p>` +
		`<button>Watch</button></article>`
	page = `<html><body><main><p>` + text + `</p><section aria-roledescription="carousel"><div aria-live="polite">Slide 1 of 2` +
		`</div>` + card + `</section><div class="grid">` + card + `</div><p>` + text + `</p></main></body></html>`
	_, rich = lr.getContent(context.Background(), page, "http://example.com/p", nil)
	assert.Equal(t, 1, strings.Count(rich, "Maximum efficiency"), "the carousel holds the grid's cards besides its counter")
}
