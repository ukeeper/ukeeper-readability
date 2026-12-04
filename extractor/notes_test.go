package extractor

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestGetContentKeepsReferencedNotes(t *testing.T) {
	text := strings.Repeat("Words of the article, with commas, many of them. ", 10)
	lr := UReadability{TimeOut: 30 * time.Second, SnippetSize: 200}
	get := func(body string) string {
		_, rich := lr.getContent(context.Background(), `<html><body><article>`+body+`</article></body></html>`,
			"http://example.com/p", nil)
		return rich
	}

	rich := get(`<p>` + text + `Jev saved its server.<sup class="ref"><a href="#note-1" id="ref-1">1</a></sup></p>` +
		`<aside class="note" id="note-1"><span class="n" aria-hidden="true">1</span><span>Sixteen of 48 wordings.</span></aside>` +
		`<p>` + text + `</p>`)
	assert.Contains(t, rich, `<h2>Notes</h2><div id="note-1"><p><a href="#ref-1">1.</a> <span>Sixteen of 48 wordings.</span></p></div>`,
		"a note readeck drops is appended with a link back to its reference")
	assert.Contains(t, rich, `id="ref-1"`, "the reference keeps its id")

	rich = get(`<p>` + text + `Claim.<sup><a href="#fn-a">a</a></sup></p><div class="footnote" id="fn-a" hidden>The source.</div><p>` + text + `</p>`)
	assert.Contains(t, rich, `id="ukeeper-ref-fn-a"`, "a reference without an id gets one")
	assert.Contains(t, rich, `<div id="fn-a"><p><a href="#ukeeper-ref-fn-a">a.</a> The source.</p></div>`)

	rich = get(`<p>` + text + `Scored higher<sup><a href="#footnote-1" id="footnote-ref-1" role="doc-noteref">1</a></sup>.</p>` +
		`<aside class="sidebar"><ol><li id="footnote-1"><span class="caption">01</span>Parallel compute.` +
		`<a href="#footnote-ref-1" role="doc-backlink">↩</a></li></ol></aside><p>` + text + `</p>`)
	assert.Contains(t, rich, `<div id="footnote-1"><p>Parallel compute.<a href="#footnote-ref-1" role="doc-backlink">↩</a></p></div>`,
		"a note with its own link back keeps it, without its printed number and without a second link")

	rich = get(`<p>` + text + `Two paragraphs.<sup><a href="#note-2" id="ref-2">2</a></sup></p>` +
		`<aside class="note" id="note-2"><p>First part.</p><p>Second part.</p></aside><p>` + text + `</p>`)
	assert.Contains(t, rich, `<div id="note-2"><p><a href="#ref-2">2.</a> First part.</p><p>Second part.</p></div>`,
		"a note of paragraphs keeps them, with the link back in the first")

	rich = get(`<p>` + text + `Kramdown.<sup id="fnref:1" role="doc-noteref"><a href="#fn:1">1</a></sup></p>` +
		`<aside class="sidebar"><ol><li id="fn:1" role="doc-endnote"><p>The note. <a href="#fnref:1">↩</a></p></li></ol></aside><p>` +
		text + `</p>`)
	assert.Contains(t, rich, `<div id="fn:1"><p>The note. <a href="#fnref:1">↩</a></p></div>`,
		"a note linking back to the superscript around the reference keeps its link and gets no second one")

	rich = get(`<p>` + text + `Apple.<sup><a href="#footnote-d">Δ</a></sup></p>` +
		`<aside class="sidebar"><p class="footnote" id="footnote-d"><small> Δ </small> Delta note.</p></aside><p>` + text + `</p>`)
	assert.Contains(t, rich, `<a href="#ukeeper-ref-footnote-d">Δ.</a>  Delta note.`,
		"Apple's Δ is a marker, and the Δ the note prints is dropped")

	long := strings.Repeat("字", 1001)
	rich = get(`<p>` + text + `Long.<sup><a href="#note-l" id="ref-l">3</a></sup></p><aside class="note" id="note-l">` + long +
		`</aside><p>` + text + `</p>`)
	assert.Contains(t, rich, long, "the length of a note counts characters, not bytes")

	rich = get(`<p>` + text + `By hand.<sup><a href="#fn1" id="ref1">1</a></sup></p>` +
		`<aside><p><a id="fn1" href="#ref1">1.</a> The handwritten note text.</p></aside><p>` + text + `</p>`)
	assert.Contains(t, rich, `<div id="fn1"><p><a href="#ref1">1.</a>  The handwritten note text.</p></div>`,
		"an id on the note's own number link takes the paragraph around it")
	assert.Equal(t, 1, strings.Count(rich, `id="fn1"`), "the id is not repeated inside the note")

	rich = get(`<p>` + text + `Span.<sup><a href="#fn2" id="ref2">2</a></sup></p>` +
		`<aside><p class="footnote"><span id="fn2">The span note</span> and more.</p></aside><p>` + text + `</p>`)
	assert.Contains(t, rich, `The span note`)
	assert.Equal(t, 1, strings.Count(rich, `id="fn2"`), "the id of the inline element is not repeated inside the note")

	rich = get(`<p>` + text + `Listed.<sup><a href="#notes" id="r1">*</a></sup></p>` +
		`<aside><ol class="notes" id="notes"><li>First listed note.</li><li>Second listed note.</li></ol></aside><p>` + text + `</p>`)
	assert.Contains(t, rich, `<div id="notes"><ol class="notes"><li><a href="#r1">*.</a> First listed note.</li><li>Second listed note.</li></ol></div>`,
		"a note that is a list stays a list, with the link back in its first item")

	rich = get(`<p>` + text + `Hidden list.<sup><a href="#notes-h" id="r-h">*</a></sup></p>` +
		`<aside><ol class="notes" id="notes-h" hidden><li>Hidden listed note.</li></ol></aside><p>` + text + `</p>`)
	assert.Contains(t, rich, `<div id="notes-h"><ol class="notes"><li><a href="#r-h">*.</a> Hidden listed note.</li></ol></div>`,
		"a list note the page hides is shown")

	rich = get(`<p>` + text + `Hidden quote.<sup><a href="#fn-q" id="r-q">1</a></sup></p>` +
		`<aside><blockquote class="footnote" id="fn-q" style="display:none">Quoted note.</blockquote></aside><p>` + text + `</p>`)
	assert.Contains(t, rich, `<div id="fn-q"><blockquote class="footnote"><a href="#r-q">1.</a> Quoted note.</blockquote></div>`,
		"a quote note the page hides by style is shown")

	rich = get(`<p>` + text + `Card.<sup><a href="#fn-c" id="r-c">1</a></sup></p>` +
		`<aside><li class="footnote" id="fn-c">Opening text. <div><p>Later paragraph.</p></div></li></aside><p>` + text + `</p>`)
	assert.Contains(t, rich, `<div id="fn-c"><a href="#r-c">1.</a> Opening text. <div><p>Later paragraph.</p></div></div>`,
		"the link back goes in front of the note's first text, not its first paragraph")

	rich = get(`<p>` + text + `Empty anchor.<sup><a href="#fn5" id="r5">5</a></sup></p>` +
		`<aside><p class="footnote"><a id="fn5"></a><sup>5</sup> The note text.</p></aside><p>` + text + `</p>`)
	assert.NotContains(t, rich, `<sup>5</sup> The note text.`, "the printed number after an empty anchor is dropped")
	assert.Contains(t, rich, `The note text.`)

	rich = get(`<p>` + text + `Twice.<sup><a href="#fn-t">6</a></sup> Again.<sup><a href="#fn-t">6</a></sup></p>` +
		`<aside><p class="footnote" id="fn-t">Cited twice.</p></aside><p>` + text + `</p>`)
	assert.Contains(t, rich, `<div id="fn-t"><p><a href="#ukeeper-ref-fn-t">6.</a> <a href="#ukeeper-ref-fn-t-2">↩</a> Cited twice.</p></div>`,
		"a note cited twice links back to both citations")
	assert.Contains(t, rich, `<a href="#fn-t" id="ukeeper-ref-fn-t-2">6</a>`, "the second citation gets an id of its own")

	rich = get(`<p>` + text + `Padded.<sup><a href="#note-p" id="ref-p">1</a></sup></p>` +
		`<aside id="note-p"><p><sup>01</sup> Source details.</p></aside><p>` + text + `</p>`)
	assert.Contains(t, rich, `<div id="note-p"><p><a href="#ref-p">1.</a>  Source details.</p></div>`,
		"the number printed at the start of the note's first paragraph is dropped")

	rich = get(`<p>` + text + `A.<sup id="fnref1"><a href="#fn1">1</a></sup> B.<sup id="fnref1-2"><a href="#fn1">1</a></sup></p>` +
		`<aside><ol><li id="fn1" role="doc-endnote">The note. <a href="#fnref1" role="doc-backlink">↩</a></li></ol></aside><p>` + text + `</p>`)
	assert.Contains(t, rich, `<div id="fn1"><p><a href="#fnref1-2">↩</a> The note. <a href="#fnref1" role="doc-backlink">↩</a></p></div>`,
		"a note with its own link back to the first citation gets one to the second")

	rich = get(`<p>` + text + `Block number.<sup><a href="#note-b" id="ref-b">1</a></sup></p>` +
		`<aside class="note" id="note-b"><p>1</p><p>Note body.</p></aside><p>` + text + `</p>`)
	assert.Contains(t, rich, `<div id="note-b"><p><a href="#ref-b">1.</a> Note body.</p></div>`,
		"a printed number that is a block of its own is dropped")

	rich = get(`<p>` + text + `Rule.<sup><a href="#note-r" id="ref-r">1</a></sup></p>` +
		`<aside class="note" id="note-r">First source.<hr>Second source.</aside><p>` + text + `</p>`)
	assert.Contains(t, rich, `<div id="note-r"><a href="#ref-r">1.</a> First source.<hr/>Second source.</div>`,
		"a note with a rule is not wrapped in a paragraph")

	rich = get(`<p>` + text + `Details.<sup><a href="#note-s" id="ref-s">1</a></sup></p>` +
		`<aside class="note" id="note-s">First source.<details><summary>More</summary>Second.</details> tail</aside><p>` + text + `</p>`)
	assert.Contains(t, rich, `<div id="note-s"><a href="#ref-s">1.</a> First source.<details>`,
		"a note holding details is not wrapped in a paragraph")

	rich = get(`<p>` + text + `Icon.<sup><a href="#note-v" id="ref-v">1</a></sup></p>` +
		`<aside class="note" id="note-v">See <svg width="8" height="8"><path d="M0 0"></path></svg> here.</aside><p>` + text + `</p>`)
	assert.Contains(t, rich, `<div id="note-v"><p><a href="#ref-v">1.</a> See <svg`,
		"the parts of an inline drawing do not stop a note from being a paragraph")

	rich = get(`<p>` + text + `Inner.<a href="#fn-i"><sup id="r-i">1</sup></a></p>` +
		`<aside><p class="footnote" id="fn-i">The note. <a href="#r-i">↩</a></p></aside><p>` + text + `</p>`)
	assert.Contains(t, rich, `<div id="fn-i"><p>The note. <a href="#r-i">↩</a></p></div>`,
		"a link back to the superscript inside the reference counts as the note's own")

	rich = get(`<p>` + text + `Dotted.<sup><a href="#note-d" id="ref-d">1.</a></sup></p>` +
		`<aside class="note" id="note-d">Dotted note.</aside><p>` + text + `</p>`)
	assert.Contains(t, rich, `<a href="#ref-d">1.</a> Dotted note.`, "a dotted reference gets one dot in the link back")

	rich = get(`<p>` + text + `One.<sup><a href="#fn-2" id="r2">2</a></sup> All.<sup><a href="#notes-c" id="r0">*</a></sup></p>` +
		`<aside><ol class="notes" id="notes-c"><li id="fn-1">First.</li><li id="fn-2">Second.</li></ol></aside><p>` + text + `</p>`)
	assert.Equal(t, 1, strings.Count(rich, `Second.`), "a note inside a note already appended is not appended again")
	assert.Equal(t, 1, strings.Count(rich, `id="fn-2"`))

	rich = get(`<p>` + text + `Item first.<sup><a href="#fn-22" id="ry">2</a></sup> All.<sup><a href="#notes-y" id="r0y">*</a></sup></p>` +
		`<aside><ol class="notes" id="notes-y"><li id="fn-21">First.</li><li id="fn-22">Second.</li></ol></aside><p>` + text + `</p>`)
	assert.Contains(t, rich, `<div id="fn-22"><p><a href="#ry">2.</a> Second.</p></div>`, "the cited item is a note of its own")
	assert.NotContains(t, rich, `<div id="notes-y">`, "the list of cited notes is not appended whole, whatever the order")

	rich = get(`<p>` + text + `All first.<sup><a href="#notes-z" id="r0z">*</a></sup> Item.<sup><a href="#fn-32" id="rz">2</a></sup></p>` +
		`<aside><ol class="notes" id="notes-z"><li id="fn-31">First.</li><li id="fn-32">Second.</li></ol></aside><p>` + text + `</p>`)
	assert.Contains(t, rich, `<div id="fn-32"><p><a href="#rz">2.</a> Second.</p></div>`,
		"the cited item is a note of its own when the list is cited first")
	assert.NotContains(t, rich, `<div id="notes-z">`)

	for _, tc := range []struct{ note, want string }{
		{"1 in 5 adults agree.", `<a href="#ref-n">1.</a> 1 in 5 adults agree.`},
		{"01. Zero padded.", `<a href="#ref-n">1.</a> Zero padded.`},
		{"1.\u00a0Non-breaking.", `<a href="#ref-n">1.</a> Non-breaking.`},
		{"[1] Bracketed.", `<a href="#ref-n">1.</a> Bracketed.`},
	} {
		rich = get(`<p>` + text + `N.<sup><a href="#note-n" id="ref-n">1</a></sup></p><aside class="note" id="note-n">` + tc.note +
			`</aside><p>` + text + `</p>`)
		assert.Contains(t, rich, tc.want, "a printed number is dropped only when marked as a label: %q", tc.note)
	}

	for _, tc := range []struct{ marker, note, want string }{
		{"†", "† Source details.", `<a href="#ref-m">†.</a> Source details.`},
		{"*", "* Prices exclude tax.", `<a href="#ref-m">*.</a> Prices exclude tax.`},
		{"¹", "¹ Source.", `<a href="#ref-m">¹.</a> Source.`},
		{"*", "*Prices exclude tax.", `<a href="#ref-m">*.</a> Prices exclude tax.`},
		{"1", "[1]. Source details.", `<a href="#ref-m">1.</a> Source details.`},
	} {
		rich = get(`<p>` + text + `M.<sup><a href="#note-m" id="ref-m">` + tc.marker + `</a></sup></p><aside class="note" id="note-m">` +
			tc.note + `</aside><p>` + text + `</p>`)
		assert.Contains(t, rich, tc.want, "a symbol printed as text is dropped: %q", tc.note)
	}

	rich = get(`<p>` + text + `Kept.<sup><a href="#fn1k" id="r1k">1</a></sup></p>` +
		`<div class="footnotes"><div id="fn1k"><p id="fn1k-text">The note text that readeck keeps in place.</p></div></div>`)
	assert.Equal(t, 1, strings.Count(rich, "The note text that readeck keeps in place."), "a note in the article is not appended again")

	rich = get(`<p>` + text + `Price.<span><a href="#footnote-p" aria-label="Footnote * symbol">*</a></span></p>` +
		`<aside><ol><li id="footnote-p" class="footnote"><small>*</small> Education pricing terms apply.</li></ol></aside><p>` + text + `</p>`)
	assert.Contains(t, rich, `<div id="footnote-p"><p><a href="#ukeeper-ref-footnote-p">*.</a>  Education pricing terms apply.</p></div>`,
		"a marker named a footnote by its aria-label is a reference")

	rich = get(`<p>` + text + `Bold marker.<a href="#footnote-b"><b><i>1</i></b></a></p>` +
		`<aside><div class="footnote"><a id="footnote-b" href="#footnote-anchor-b">1</a><div class="footnote-content"><p>Many are saying this.</p></div></div></aside><p>` + text + `</p>`)
	assert.Contains(t, rich, `Many are saying this.`, "a marker leading to a fragment that names a note is a reference")

	rich = get(`<p>` + text + `Ascii.<sup class="footnote" id="_footnote_named">[<a href="#_footnotedef_1" id="_footnoteref_1">1</a>]</sup></p>` +
		`<aside><div class="footnote" id="_footnotedef_1"><a href="#_footnoteref_1">1</a>. The current maintainer.</div></aside><p>` + text + `</p>`)
	assert.Contains(t, rich, `The current maintainer.`, "a citation in a named superscript is a reference")
	assert.Contains(t, rich, `1.</a> The current maintainer.`, "the full stop after a dropped number goes with it")

	rich = get(`<p>` + text + `Short kept.<sup><a href="#fn2k" id="r2k">1</a></sup></p>` +
		`<div class="footnotes"><div id="fn2k"><p id="fn2k-text">Ibid., p. 12.</p></div></div>`)
	assert.Equal(t, 1, strings.Count(rich, `id="fn2k-text"`), "a short note the article keeps under an inner id is not appended again")

	rich = get(`<p>` + text + `Ibid. as a word.<sup><a href="#note-i" id="ref-i">2</a></sup></p>` +
		`<aside class="note" id="note-i">Ibid.</aside><p>` + text + `</p>`)
	assert.Contains(t, rich, `<div id="note-i"><p><a href="#ref-i">2.</a> Ibid.</p></div>`,
		"a short note is appended even when its words occur in the article")

	rich = get(`<p>` + text + `Text number.<sup><a href="#note-t" id="ref-t">1</a></sup></p>` +
		`<aside class="note" id="note-t">1. Source details.</aside><p>` + text + `</p>`)
	assert.Contains(t, rich, `<div id="note-t"><p><a href="#ref-t">1.</a> Source details.</p></div>`,
		"a number the note prints as text is dropped")

	rich = get(`<p>` + text + `X.<sup><a href="#fn1">1</a></sup> Y.<sup><a href="#fn1-2">2</a></sup> Z.<sup><a href="#fn1">1</a></sup></p>` +
		`<aside><p class="footnote" id="fn1">One.</p><p class="footnote" id="fn1-2">Two.</p></aside><p>` + text + `</p>`)
	for _, id := range []string{"ukeeper-ref-fn1", "ukeeper-ref-fn1-2", "ukeeper-ref-fn1-3"} {
		assert.LessOrEqual(t, strings.Count(rich, `id="`+id+`"`), 1, "generated ids are unique: %s", id)
	}
	assert.Equal(t, 3, strings.Count(rich, `id="ukeeper-ref-`), "each citation has an id")

	for name, body := range map[string]string{
		"a table row": `<p>` + text + `Row.<sup><a href="#fn1" id="r1">1</a></sup></p>` +
			`<aside><table><tr class="footnote" id="fn1"><td>1</td><td>Cell A</td><td>Cell B</td></tr></table></aside><p>` + text + `</p>`,
		"hidden note inside the paragraph of its reference": `<p>` + text + `Claim.<sup><a href="#fn1">1</a></sup>` +
			`<span class="footnote" id="fn1" hidden>The hidden note.</span> More text after.</p><p>` + text + `</p>`,
		"several hand-written notes in one block": `<p>` + text + `A<sup><a href="#fn1" id="r1">1</a></sup> B<sup><a href="#fn2" id="r2">2</a></sup></p>` +
			`<aside><p class="footnotes"><sup id="fn1">1</sup> First.<br><sup id="fn2">2</sup> Second.</p></aside><p>` + text + `</p>`,
		"a note holding a heading": `<p>` + text + `<sup><a href="#note-h">1</a></sup></p>` +
			`<aside class="note" id="note-h"><h3>Section</h3><p>Text.</p></aside><p>` + text + `</p>`,
		"contents link to a heading":           `<nav><a href="#two">Section two</a></nav><p>` + text + `</p><h2 id="two">Two</h2><p>` + text + `</p>`,
		"marker to an element that is no note": `<p>` + text + `<sup><a href="#box">2</a></sup></p><aside><div id="box">Box</div></aside>`,
		"note already in the article":          `<p>` + text + `<sup><a href="#n1">1</a></sup></p><p class="footnote" id="n1">` + text + `</p>`,
		"link that is no marker":               `<p>` + text + ` <a href="#note-9">see the note</a></p><aside class="note" id="note-9">The note.</aside>`,
	} {
		assert.NotContains(t, get(body), "<h2>Notes</h2>", name)
	}
}

func TestAppendReferencedNotesSkipsLinksBackInNotes(t *testing.T) {
	// Substack notes appended from the page keep their classes; the number of each leads back to its reference,
	// and a reference readeck dropped with its paragraph must not bring that paragraph in as a note
	body := `<html><body><article><p>Lost <a id="footnote-anchor-9" class="footnote-anchor" href="#footnote-9">1</a> paragraph.</p>` +
		`<div class="footnote"><a class="footnote-number" href="#footnote-anchor-9" id="footnote-9">1</a>` +
		`<div class="footnote-content"><p>The note.</p></div></div></article></body></html>`
	rich := `<div><p>Kept text.</p><h2>Notes</h2><div class="footnote"><a class="footnote-number" href="#footnote-anchor-9" ` +
		`id="footnote-9">1</a><div class="footnote-content"><p>The note.</p></div></div></div>`
	assert.Equal(t, rich, appendReferencedNotes(body, rich))
}
