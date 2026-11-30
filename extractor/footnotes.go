package extractor

import (
	"fmt"
	"strings"

	"github.com/PuerkitoBio/goquery"
)

// substackFootnoteMarker is the attribute Substack puts on every footnote block of a post
const substackFootnoteMarker = `data-component-name="FootnoteToDOM"`

// substackAnchorMarker is the attribute Substack puts on every footnote reference in the text of a post
const substackAnchorMarker = `data-component-name="FootnoteAnchorToDOM"`

// substackAnchorSelector matches Substack footnote references, the links from the text to the notes
const substackAnchorSelector = `a[data-component-name="FootnoteAnchorToDOM"]`

// hasSubstackFootnotes reports whether body is a Substack post with footnotes or footnote references
func hasSubstackFootnotes(body string) bool {
	return strings.Contains(body, substackFootnoteMarker) || strings.Contains(body, substackAnchorMarker)
}

// anchorPlaceholder is the empty element that stands in for a Substack footnote reference in the general parser
const anchorPlaceholder = `<span id="ukeeper-anchor-%d"></span>`

// hideSubstackFootnoteAnchors replaces the footnote references of a Substack post with empty placeholders
// before the general parser sees the page. A reference's class and id contain "foot", for which the parser
// drops it as a page footer, and the notes would then have no reference to lead back to; a placeholder has
// no text and is not a link, so the parser scores the page as it would without references. It returns the
// page to parse and the html of each reference, in placeholder order; body is returned unchanged for pages
// without Substack footnote references
func hideSubstackFootnoteAnchors(body string) (page string, anchors []string) {
	if !strings.Contains(body, substackAnchorMarker) {
		return body, nil
	}
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(body))
	if err != nil {
		return body, nil
	}
	doc.Find(substackAnchorSelector).Each(func(_ int, s *goquery.Selection) {
		// a reference skips the parser's cleaning, so it is cleaned the way the notes are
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

// appendSubstackFootnotes adds the footnotes of a Substack post to rich, the html the general parser
// extracted from body. the parser drops them as page footers, with any pictures they hold, because their
// class contains "foot"; they are taken from the original page and appended under a "Notes" heading,
// cleaned the way the parser cleans the article (no script, style or noscript). rich is returned unchanged
// for pages without Substack footnotes and when it already holds them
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
	// the parser wraps the article in one <div>; the notes go inside it, after the article
	notesHTML := "<h2>Notes</h2>" + sb.String()
	if before, ok := strings.CutSuffix(rich, "</div>"); ok {
		return before + notesHTML + "</div>"
	}
	return rich + notesHTML
}
