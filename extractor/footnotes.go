package extractor

import (
	"fmt"
	"maps"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/PuerkitoBio/goquery"
	"golang.org/x/net/html"
)

// substackFootnoteMarker is the attribute Substack puts on every footnote block of a post
const substackFootnoteMarker = `data-component-name="FootnoteToDOM"`

// substackAnchorMarker is the attribute Substack puts on every footnote reference in the text of a post
const substackAnchorMarker = `data-component-name="FootnoteAnchorToDOM"`

// substackAnchorSelector matches Substack footnote references, the links from the text to the notes
const substackAnchorSelector = `a[data-component-name="FootnoteAnchorToDOM"]`

// anchorPlaceholder is the element that stands in for a Substack footnote reference while readeck parses the page.
// its text, a full stop, keeps readeck from deleting a paragraph that holds only the reference, and keeps a short
// paragraph whose sentence ends before the reference looking like one that ends a sentence, which readeck keeps
const anchorPlaceholder = `<span id="ukeeper-anchor-%d">.</span>`

// hideSubstackFootnoteAnchors replaces the footnote references of a Substack post with placeholders before
// readeck sees the page. readeck keeps a short paragraph next to the article only when it holds no link, and
// a reference is a link; a placeholder is not a link, so readeck scores the page much as it would without
// references. It returns the page to parse and the html of each reference, in
// placeholder order; body is returned unchanged for pages without Substack footnote references
func hideSubstackFootnoteAnchors(body string) (page string, anchors []string) {
	if !strings.Contains(body, substackAnchorMarker) {
		return body, nil
	}
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(body))
	if err != nil {
		return body, nil
	}
	doc.Find(substackAnchorSelector).Each(func(_ int, s *goquery.Selection) {
		// a reference skips readeck's cleaning, so it is cleaned the way the notes are
		s.Find("script,style,noscript").Remove()
		h, e := goquery.OuterHtml(s)
		if e != nil {
			return
		}
		s.ReplaceWithHtml(fmt.Sprintf(anchorPlaceholder, len(anchors)))
		anchors = append(anchors, h)
	})
	if len(anchors) == 0 {
		return body, nil
	}
	res, err := doc.Html()
	if err != nil {
		return body, nil
	}
	return res, anchors
}

// restoreSubstackFootnoteAnchors puts the references hideSubstackFootnoteAnchors took out back in place of
// their placeholders in rich, so each note's link back has its reference in the article again; the links
// are made absolute later, like all links in rich, and lead to the same spots on the original post
func restoreSubstackFootnoteAnchors(rich string, anchors []string) string {
	if len(anchors) == 0 {
		return rich
	}
	pairs := make([]string, 0, 2*len(anchors))
	for i, a := range anchors {
		pairs = append(pairs, fmt.Sprintf(anchorPlaceholder, i), a)
	}
	return strings.NewReplacer(pairs...).Replace(rich)
}

// substackFootnoteSelector matches Substack footnote blocks: number, text and pictures of one note each
const substackFootnoteSelector = `div.footnote[data-component-name="FootnoteToDOM"]`

// appendSubstackFootnotes adds the footnotes of a Substack post to rich, the html readeck extracted from body.
// readeck would keep some notes and drop others, a long one could even be taken for the article, so they are
// taken out of the page before it parses it; here they are taken from the original page and appended under a
// "Notes" heading, with any pictures they hold, cleaned the way readeck cleans the article (no script, style or
// noscript). rich is returned unchanged for pages without Substack footnotes and when it already holds them
func appendSubstackFootnotes(body, rich string) string {
	if !strings.Contains(body, substackFootnoteMarker) || strings.Contains(rich, substackFootnoteMarker) {
		return rich
	}
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(body))
	if err != nil {
		return rich
	}
	notes := doc.Find(substackFootnoteSelector)
	notes.Find("script,style,noscript").Remove()
	var sb strings.Builder
	notes.Each(func(_ int, s *goquery.Selection) {
		if h, e := goquery.OuterHtml(s); e == nil {
			sb.WriteString(h)
		}
	})
	if sb.Len() == 0 {
		return rich
	}
	// readeck wraps the article in one <div>; the notes go inside it, after the article
	notesHTML := "<h2>Notes</h2>" + sb.String()
	if before, ok := strings.CutSuffix(rich, "</div>"); ok {
		return before + notesHTML + "</div>"
	}
	return rich + notesHTML
}

// reNoteName matches a class, id or role that names a note, as note-4, footnote, fn3 or doc-endnote
var reNoteName = regexp.MustCompile(`(?i)(^|[-_\s])(foot|end|side)?notes?([-_\s\d]|$)|(^|[-_\s])fn[-_]?\d|doc-(foot|end)note`)

// maxReferencedNotes bounds how many notes appendReferencedNotes adds, and maxNoteText how long one may be
const (
	maxReferencedNotes = 100
	maxNoteText        = 3000
)

// appendReferencedNotes appends the notes the article links to but readeck left out, as a page that keeps its notes
// in asides next to the text does: each link in rich to #id whose target is missing from rich and is a note on the
// page (an aside, or an element whose class, id or role names a note, holding up to maxNoteText characters and no
// heading) is followed, under a "Notes" heading, by that note with a link back to the reference, so a reader can
// show it as a footnote. elements hidden from screen readers, as a note's printed number, are left out of the note.
// rich is returned unchanged when there is no such note
func appendReferencedNotes(body, rich string) string {
	if !strings.Contains(rich, `href="#`) {
		return rich
	}
	page, err := goquery.NewDocumentFromReader(strings.NewReader(body))
	if err != nil {
		return rich
	}
	article, err := goquery.NewDocumentFromReader(strings.NewReader(rich))
	if err != nil {
		return rich
	}
	// ids are looked up once, so a page with many references is not scanned for each of them
	inArticle := map[string]bool{}
	for _, n := range article.Find("[id]").EachIter() {
		inArticle[n.AttrOr("id", "")] = true
	}
	onPage := map[string]*goquery.Selection{}
	for _, n := range page.Find("[id]").EachIter() {
		if pid := n.AttrOr("id", ""); onPage[pid] == nil {
			onPage[pid] = n
		}
	}
	// a note readeck kept under another id, as when it drops the id of a wrapper, is in the text already
	articleText := strings.Join(strings.Fields(article.Text()), " ")
	// the ids the article's references lead to; a note holding one of them is a list of notes, taken one by one
	cited := map[string]bool{}
	for _, ref := range article.Find(`a[href^="#"]`).EachIter() {
		if id := strings.TrimPrefix(ref.AttrOr(attrHref, ""), "#"); id != "" && !inArticle[id] && noteMarker(ref) && !inNote(ref) {
			cited[id] = true
		}
	}
	// ids given to references are new to the article
	used := maps.Clone(inArticle)
	var notes []*pendingNote
	byID := map[string]*pendingNote{}
	tried := map[string]bool{}
	for _, ref := range article.Find(`a[href^="#"]`).EachIter() {
		id := strings.TrimPrefix(ref.AttrOr(attrHref, ""), "#")
		if id == "" || inArticle[id] || !noteMarker(ref) || inNote(ref) {
			continue
		}
		if p := byID[id]; p != nil {
			p.cite(ref, used)
			continue
		}
		if tried[id] || len(notes) >= maxReferencedNotes {
			continue
		}
		tried[id] = true
		p := referencedNote(onPage[id], ref, id)
		if p == nil || holdsCited(p, cited) || overlapsTaken(p, notes) || inText(articleText, p.note) ||
			holdsKept(p, inArticle) {
			// a note inside a note already taken, or around one, would repeat it
			continue
		}
		p.cite(ref, used)
		byID[id] = p
		notes = append(notes, p)
	}
	var sb strings.Builder
	for _, p := range notes {
		if noteHTML, ok := noteMarkup(p.note, p.lead()); ok {
			_, _ = sb.WriteString(`<div id="` + html.EscapeString(p.id) + `">` + noteHTML + `</div>`)
		}
	}
	if sb.Len() == 0 {
		return rich
	}
	out, err := article.Find("body").Html()
	if err != nil {
		return rich
	}
	notesHTML := "<h2>Notes</h2>" + sb.String()
	// readeck wraps the article in one <div>; the notes go inside it, after the article
	if before, ok := strings.CutSuffix(out, "</div>"); ok {
		return before + notesHTML + "</div>"
	}
	return out + notesHTML
}

// pendingNote is a note found on the page, with the ids of the references to it it links back to
type pendingNote struct {
	id    string
	note  *goquery.Selection // a copy of the note, cleaned
	label string             // the text of the first reference, as "1"
	own   bool               // the note links back to its first reference on its own
	backs []string           // ids of the references the note is to link back to
	orig  *html.Node         // the note on the page, which another note may hold or sit in
}

// minDuplicateText is how long a note must be, in characters, to be taken for one the article holds already
const minDuplicateText = 20

// inText reports whether the text of note, long enough to tell, is in the article's text already
func inText(articleText string, note *goquery.Selection) bool {
	text := strings.Join(strings.Fields(note.Text()), " ")
	return utf8.RuneCountInString(text) >= minDuplicateText && strings.Contains(articleText, text)
}

// holdsKept reports whether the note p holds, on the page, an element whose id the article has: readeck kept the
// note, under that inner id, and dropped the id of its wrapper
func holdsKept(p *pendingNote, inArticle map[string]bool) bool {
	for _, n := range goquery.NewDocumentFromNode(p.orig).Find("[id]").EachIter() {
		if inArticle[n.AttrOr("id", "")] {
			return true
		}
	}
	return false
}

// holdsCited reports whether the note p holds, on the page, an element with an id other than its own that some
// reference leads to: p is a list of notes then, and its notes are taken one by one, whatever order the article
// cites them in
func holdsCited(p *pendingNote, cited map[string]bool) bool {
	for _, n := range goquery.NewDocumentFromNode(p.orig).Find("[id]").EachIter() {
		if id := n.AttrOr("id", ""); cited[id] && id != p.id {
			return true
		}
	}
	return false
}

// overlapsTaken reports whether the note p is on the page inside one of notes, or holds one of them
func overlapsTaken(p *pendingNote, notes []*pendingNote) bool {
	inside := func(n, outer *html.Node) bool {
		for ; n != nil; n = n.Parent {
			if n == outer {
				return true
			}
		}
		return false
	}
	for _, q := range notes {
		if inside(p.orig, q.orig) || inside(q.orig, p.orig) {
			return true
		}
	}
	return false
}

// cite records a reference to the note: unless the note already links back to it, or to the superscript around
// it, the reference gets an id, its own or the superscript's or a new one, for a link back from the note, so a
// reader can pair every citation with the note and not only the first
func (p *pendingNote) cite(ref *goquery.Selection, used map[string]bool) {
	ids := []string{ref.AttrOr("id", ""), ref.Closest("sup").AttrOr("id", ""), ref.Find("sup").AttrOr("id", "")}
	for _, id := range ids {
		if id != "" && p.note.Find(`a[href="#`+id+`"]`).Length() > 0 {
			return
		}
	}
	refID := ""
	for _, id := range ids {
		if refID == "" {
			refID = id
		}
	}
	if refID == "" {
		// a new id no element of the article has, nor any given before
		refID = "ukeeper-ref-" + p.id
		for k := 2; used[refID]; k++ {
			refID = "ukeeper-ref-" + p.id + "-" + strconv.Itoa(k)
		}
		used[refID] = true
		ref.SetAttr("id", refID)
	}
	p.backs = append(p.backs, refID)
}

// lead returns the links back the note opens with: the label of the reference for the first citation, when the
// note has no link back of its own, and an arrow for each further one
func (p *pendingNote) lead() string {
	var sb strings.Builder
	for i, back := range p.backs {
		text := "↩"
		if i == 0 && !p.own {
			text = strings.TrimRight(p.label, ".") + "."
		}
		_, _ = sb.WriteString(`<a href="#` + html.EscapeString(back) + `">` + html.EscapeString(text) + `</a> `)
	}
	return sb.String()
}

// referencedNote returns the note target is, or the block around it, as a pendingNote for the reference ref to
// id, see appendReferencedNotes; nil when there is no such note
func referencedNote(target, ref *goquery.Selection, id string) *pendingNote {
	if target == nil {
		return nil
	}
	note := target
	// an id on an inline element, as the number link a hand-written note opens with, marks the block around it
	if target.Is(inlineTags) {
		note = target.Closest(noteBlocks)
		// the block must hold this note only: not its reference, as the paragraph around a hidden note does, and
		// no other element with an id, as a block of several hand-written notes has
		if note.Find(`a[href="#`+id+`"]`).Length() > 0 || note.Find("[id]").Length() > 1 {
			return nil
		}
	}
	if note.Length() == 0 || !isNote(note, target) {
		return nil
	}
	orig := note.Nodes[0]
	note = note.Clone()
	note.Find(`script,style,noscript,[aria-hidden="true"]`).Remove()
	note.Find(`[id="` + id + `"]`).RemoveAttr("id")
	note.RemoveAttr("id") // the appended block carries the id
	// a page hides its notes until a script shows them; the copy is shown, as a list or table note keeps its own tag
	note.RemoveAttr("hidden").RemoveAttr("aria-hidden").RemoveAttr("style")
	if strings.TrimSpace(note.Text()) == "" {
		return nil
	}
	label := strings.Join(strings.Fields(ref.Text()), " ")
	// the number a link back shows takes the place of the one the note prints for itself
	dropPrintedNumber(note, label)
	// the note may already link back, to the reference or to the superscript around it, and then keeps its own
	// link and is not given a second one
	own := false
	for _, back := range []string{ref.AttrOr("id", ""), ref.Closest("sup").AttrOr("id", ""), ref.Find("sup").AttrOr("id", "")} {
		if back != "" && note.Find(`a[href="#`+back+`"]`).Length() > 0 {
			own = true
		}
	}
	return &pendingNote{id: id, note: note, label: label, own: own, orig: orig}
}

// inlineTags are the elements whose id marks the block around them as the note, and noteBlocks the blocks a note
// may be
const (
	inlineTags = "a,span,sup,sub,small,em,strong,b,i,cite,code"
	noteBlocks = "p,li,dd,div,aside,blockquote"
)

// noteBlockTags are the elements the link back goes into on its way to the first text of a note
const noteBlockTags = "p,div,section,article,aside,header,footer,li,dd,dt,ul,ol,dl,blockquote,figure,figcaption," +
	"table,thead,tbody,tfoot,tr,td,th,pre,h1,h2,h3,h4,h5,h6"

// noteMarkup returns the markup of note with lead, the link back, in front of its first text, however deep in its
// blocks that text sits. A note that is a list or a table stays one; a note of text only is a paragraph
func noteMarkup(note *goquery.Selection, lead string) (string, bool) {
	if lead != "" {
		placeLead(note, lead)
	}
	if note.Is("ul,ol,dl,table,pre,blockquote,figure") {
		out, err := goquery.OuterHtml(note)
		return out, err == nil
	}
	inner, err := note.Html()
	// a paragraph may hold only phrasing content; anything else, as a rule or details, would end it
	if onlyPhrasing(note) {
		return "<p>" + inner + "</p>", err == nil
	}
	return inner, err == nil
}

// phrasingTags are the elements a paragraph may hold
const phrasingTags = "a,abbr,b,bdi,bdo,br,cite,code,data,del,dfn,em,i,img,ins,kbd,mark,math,q,s,samp,small,span," +
	"strong,sub,sup,svg,time,u,var,wbr"

// onlyPhrasing reports whether every element inside s is phrasing content, so s can be a paragraph's content
func onlyPhrasing(s *goquery.Selection) bool {
	for _, n := range s.Find("*").EachIter() {
		// what sits in an svg or a math formula is theirs and not the paragraph's
		if n.Closest("svg,math").Length() > 0 && !n.Is("svg,math") {
			continue
		}
		if !n.Is(phrasingTags) {
			return false
		}
	}
	return true
}

// placeLead inserts lead in front of the first text of s, going into the blocks that open it
func placeLead(s *goquery.Selection, lead string) {
	for _, c := range s.Contents().EachIter() {
		n := c.Nodes[0]
		if n.Type == html.CommentNode || n.Type == html.TextNode && strings.TrimSpace(n.Data) == "" {
			continue
		}
		if n.Type == html.ElementNode && c.Is(noteBlockTags) {
			placeLead(c, lead)
			return
		}
		c.BeforeHtml(lead)
		return
	}
	s.AppendHtml(lead)
}

// reAfterNumber matches the mark a note prints after its number, as the full stop in "3. The note"
var reAfterNumber = regexp.MustCompile(`^[.)\]][\s\p{Zs}]*`)

// dropPrintedNumber removes the marker a note prints for itself at its start, as Anthropic's "01" for note 1 or
// Apple's "Δ", when it is an element of its own: the link back added in its place shows the marker
func dropPrintedNumber(note *goquery.Selection, label string) {
	want := bareMarker(label)
	if want == "" {
		return
	}
	for n := note.Nodes[0].FirstChild; n != nil; n = n.NextSibling {
		if n.Type == html.CommentNode || n.Type == html.TextNode && strings.TrimSpace(n.Data) == "" {
			continue
		}
		if n.Type == html.TextNode {
			n.Data = textMarker(want).ReplaceAllString(n.Data, "")
			return
		}
		if n.Type != html.ElementNode {
			return
		}
		first := goquery.NewDocumentFromNode(n).Selection
		// an empty anchor, as the one that carried the note's id, comes before the printed number
		if strings.TrimSpace(first.Text()) == "" && first.Find("img,svg").Length() == 0 && !first.Is("img,svg") {
			continue
		}
		if sameMarker(bareMarker(first.Text()), want) {
			// the full stop or bracket printed after the number goes with it, as in "<a>3</a>. The note"
			if next := n.NextSibling; next != nil && next.Type == html.TextNode {
				next.Data = reAfterNumber.ReplaceAllString(next.Data, "")
			}
			first.Remove()
			return
		}
		// the number may open the first paragraph of the note
		if first.Is(noteBlockTags) {
			dropPrintedNumber(first, label)
		}
		return
	}
}

// bareMarker returns a marker without the brackets and full stop around it, as "1" for "[1]."
func bareMarker(s string) string { return strings.Trim(strings.TrimSpace(s), "[]().") }

// sameMarker reports whether two bare markers are the same, numbers by value, as "01" and "1"
func sameMarker(got, want string) bool {
	if got == want {
		return true
	}
	g, errG := strconv.Atoi(got)
	w, errW := strconv.Atoi(want)
	return errG == nil && errW == nil && g == w
}

// textMarker returns the expression for the marker want printed as text at the start of a note. a number or a
// letter counts only when marked as a label, "1.", "1)", "[1]" or "(1)", leading zeros as in "01." too: in "1 in 5
// adults" the number is the note's own. a symbol, as "*", "†" or "¹", starts no sentence and needs no mark or
// space after it
func textMarker(want string) *regexp.Regexp {
	num := regexp.QuoteMeta(want)
	if k, err := strconv.Atoi(want); err == nil {
		num = "0*" + strconv.Itoa(k)
	}
	mark, gap := `[.)]`, `(?:[\s\p{Zs}]+|$)`
	if !reASCIIAlnum.MatchString(want) {
		mark, gap = `[.)]?`, `[\s\p{Zs}]*`
	}
	return regexp.MustCompile(`^[\s\p{Zs}]*(?:\[` + num + `\]\.?|\(` + num + `\)\.?|` + num + mark + `)` + gap)
}

// reASCIIAlnum matches an ASCII letter or digit
var reASCIIAlnum = regexp.MustCompile(`[A-Za-z0-9]`)

// reMarker matches the text of a note reference: "1", "[12]", "(3)", "12)", a single letter or a lower-case Roman
// numeral, superscript digits, or "*", "†", the "◊" and "Δ" Apple uses and the like, as the Pop-up Footnotes
// plugin recognizes them
var reMarker = regexp.MustCompile(`^[\[(]?(\d{1,4}|[a-z]|(?:x{0,3}(?:ix|iv|v?i{0,3})))[\])]?\.?$|^[¹²³⁴⁵⁶⁷⁸⁹⁰]{1,4}$|^[*†‡§¶#◊Δ‖※]{1,3}$`)

// inNote reports whether link a sits in a block named a note, as the number of a Substack note that leads back to
// its reference does: such a link is the note's own and no reference. an inline element around it, as Asciidoctor's
// <sup id="_footnote_x"> around a citation, does not count
func inNote(a *goquery.Selection) bool {
	for _, p := range a.Parents().EachIter() {
		if !p.Is(inlineTags) && namesNote(p) {
			return true
		}
	}
	return false
}

// reFootnoteLabel matches a link's accessible name that calls it a note reference, as Apple's "Footnote * symbol"
var reFootnoteLabel = regexp.MustCompile(`(?i)\b(foot|end)?notes?\b`)

// noteMarker reports whether link a is a note reference: its text reads as a marker and it is a superscript, holds
// one, is typed doc-noteref, is named a note by its aria-label, as Apple's superscript styled by CSS is, or leads
// to a fragment that names a note, as "#footnote-1"
func noteMarker(a *goquery.Selection) bool {
	text := strings.TrimSpace(a.Text())
	if text == "" || !reMarker.MatchString(text) {
		return false
	}
	return a.Closest("sup").Length() > 0 || a.Find("sup").Length() > 0 || a.AttrOr("role", "") == "doc-noteref" ||
		reFootnoteLabel.MatchString(a.AttrOr("aria-label", "")) ||
		reNoteName.MatchString(strings.TrimPrefix(a.AttrOr(attrHref, ""), "#"))
}

// isNote reports whether s, the block around target or target itself, is a note a reference can point at: an
// aside, or a block whose class, id or role, or those of target, name a note, holding up to maxNoteText characters
// and no heading, so a section or a contents entry is not taken for one; a part of a table is no note
func isNote(s, target *goquery.Selection) bool {
	if s.Find("h1,h2,h3,h4,h5,h6,nav,article,section").Length() > 0 ||
		s.Is("h1,h2,h3,h4,h5,h6,section,article,nav,tr,td,th,thead,tbody,tfoot,caption") {
		return false
	}
	if n := utf8.RuneCountInString(strings.Join(strings.Fields(s.Text()), " ")); n == 0 || n > maxNoteText {
		return false
	}
	return s.Is("aside") || namesNote(s) || namesNote(target)
}

// namesNote reports whether the class, id, role or epub:type of s names a note
func namesNote(s *goquery.Selection) bool {
	for _, name := range []string{s.AttrOr(attrClass, ""), s.AttrOr("id", ""), s.AttrOr("role", ""), s.AttrOr("epub:type", "")} {
		if reNoteName.MatchString(name) {
			return true
		}
	}
	return false
}
