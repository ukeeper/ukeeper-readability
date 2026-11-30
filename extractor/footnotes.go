package extractor

import (
	"strings"

	"github.com/PuerkitoBio/goquery"
)

// substackFootnoteMarker is the attribute Substack puts on every footnote block of a post
const substackFootnoteMarker = `data-component-name="FootnoteToDOM"`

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
