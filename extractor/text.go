package extractor

import (
	"bytes"
	"mime"
	"net/http"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	log "github.com/go-pkgz/lgr"

	"github.com/PuerkitoBio/goquery"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
	"golang.org/x/net/html/charset"
	"golang.org/x/text/encoding"
)

const (
	// DefaultContentType is the default content type for HTML documents
	DefaultContentType = "text/html"
	// DefaultEncoding is the default character encoding for HTML documents
	DefaultEncoding = "utf-8"
)

// get clean text from html content
func (f *UReadability) getText(content, title string) string {
	// replace runs of whitespace, line breaks included, by one space, in the text and in the title alike
	cleanText := reSpaces.ReplaceAllString(htmlText(content), " ")
	if title = strings.TrimSpace(reSpaces.ReplaceAllString(title, " ")); title != "" {
		cleanText = removeWords(cleanText, title) // get rid of title in snippet
	}
	cleanText = strings.TrimSpace(reSpaces.ReplaceAllString(cleanText, " "))

	// put a space into a sentence joined to the next one, as in "end.Next"
	return reJoinedSentence.ReplaceAllString(cleanText, "$1. $2")
}

// removeWords removes the first occurrence of phrase that stands as whole words, so a title such as "Go" is
// taken out of "Go is fun" but leaves "Google" alone
func removeWords(text, phrase string) string {
	// letters, digits, combining marks, apostrophes and hyphens belong to the word, as in "can't" or "Go-based"
	isWordRune := func(r rune) bool {
		return unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r) || strings.ContainsRune("'’-", r)
	}
	for from := 0; from < len(text); {
		i := strings.Index(text[from:], phrase)
		if i < 0 {
			return text
		}
		start, end := from+i, from+i+len(phrase)
		before, _ := utf8.DecodeLastRuneInString(text[:start])
		after, _ := utf8.DecodeRuneInString(text[end:])
		if (start == 0 || !isWordRune(before)) && (end == len(text) || !isWordRune(after)) {
			return text[:start] + text[end:]
		}
		_, size := utf8.DecodeRuneInString(text[start:])
		from = start + size
	}
	return text
}

// skipped elements hold code, styles or fallback markup, not text the reader sees. the parser keeps the
// content of iframe, noembed and noframes as raw text, so walking it would copy their tags into the text
var skippedElements = map[atom.Atom]bool{
	atom.Script: true, atom.Style: true, atom.Noscript: true, atom.Template: true, atom.Title: true,
	atom.Iframe: true, atom.Noembed: true, atom.Noframes: true,
}

// block elements start and end a line, so text on either side of them never runs together
var blockElements = map[atom.Atom]bool{
	atom.Address: true, atom.Article: true, atom.Aside: true, atom.Blockquote: true, atom.Br: true,
	atom.Caption: true, atom.Dd: true, atom.Details: true, atom.Div: true, atom.Dl: true, atom.Dt: true,
	atom.Fieldset: true, atom.Figcaption: true, atom.Figure: true, atom.Footer: true, atom.Form: true,
	atom.H1: true, atom.H2: true, atom.H3: true, atom.H4: true, atom.H5: true, atom.H6: true,
	atom.Header: true, atom.Hgroup: true, atom.Hr: true, atom.Legend: true, atom.Li: true, atom.Main: true,
	atom.Menu: true, atom.Nav: true, atom.Ol: true, atom.Dialog: true, atom.Center: true,
	atom.P: true, atom.Pre: true, atom.Section: true, atom.Summary: true, atom.Table: true,
	atom.Td: true, atom.Th: true, atom.Tr: true, atom.Ul: true,
}

// htmlText returns the text of an html fragment or document as the reader sees it: text nodes keep their
// whitespace, block elements are set on their own lines, and script, style and similar bodies are dropped
func htmlText(content string) string {
	body := &html.Node{Type: html.ElementNode, Data: "body", DataAtom: atom.Body}
	nodes, err := html.ParseFragment(strings.NewReader(content), body)
	if err != nil {
		log.Printf("[WARN] failed to parse html for text, %v", err)
		return content
	}
	var b strings.Builder
	var walk func(n *html.Node)
	walk = func(n *html.Node) {
		switch n.Type {
		case html.TextNode:
			_, _ = b.WriteString(n.Data)
			return
		case html.ElementNode:
			if skippedElements[n.DataAtom] {
				return
			}
		case html.CommentNode, html.DoctypeNode:
			return
		default: // document and other container nodes: walk their children
		}
		block := n.Type == html.ElementNode && blockElements[n.DataAtom]
		if block {
			_ = b.WriteByte('\n')
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
		if block {
			_ = b.WriteByte('\n')
		}
	}
	for _, n := range nodes {
		walk(n)
	}
	return b.String()
}

// get snippet from clean text content. text longer than SnippetSize runes is cut at the last space
// before the limit and gets " ..." appended; shorter text is returned whole
func (f *UReadability) getSnippet(cleanText string) string {
	cleanText = strings.ReplaceAll(cleanText, "\n", " ")
	runes := []rune(cleanText)
	if len(runes) <= f.SnippetSize {
		return cleanText
	}
	snippet := runes[:f.SnippetSize]
	// go back in snippet and found first space
	for i, s := range slices.Backward(snippet) {
		if s == ' ' {
			snippet = snippet[:i]
			break
		}
	}
	return string(snippet) + " ..."
}

// toUtf8 detects content type and encoding and converts content to utf8.
// the encoding comes from a byte order mark, the charset of the Content-Type header or the first <meta> tag with
// a known label, in that order, as browsers pick it. content that declares no known encoding is returned
// unchanged and reported as utf-8, or by the first unknown label it declares
func (f *UReadability) toUtf8(content []byte, header http.Header) (contentType, origEncoding, result string) {
	contentType, origEncoding, result = DefaultContentType, DefaultEncoding, string(content)

	headerCT := header.Get("Content-Type")
	mt, headerLabel := parseContentType(headerCT)
	if mt != "" {
		contentType = mt
	}
	if headerLabel != "" {
		origEncoding = headerLabel // reported as is when no known encoding is found below
	}
	metaCT, metaLabels := metaCharsets(content)
	if metaCT != "" {
		contentType = metaCT
	}

	// without a content type DetermineEncoding is certain only for a byte order mark; otherwise its answer is a
	// guess from the bytes and isn't used
	enc, name, certain := charset.DetermineEncoding(content, "")
	if !certain {
		enc, name = nil, ""
	}
	if enc == nil && headerLabel != "" {
		enc, name = charset.Lookup(headerLabel)
	}
	for _, label := range metaLabels {
		if enc != nil {
			break
		}
		if enc, name = charset.Lookup(label); enc == nil && origEncoding == DefaultEncoding {
			origEncoding = label // the first unknown label is reported when no label is known
		}
		if strings.HasPrefix(name, "utf-16") { // an ascii <meta> tag can't be in a utf-16 page, so it is utf-8
			enc, name = encoding.Nop, DefaultEncoding
		}
	}

	if enc == nil {
		return contentType, origEncoding, result
	}
	origEncoding = name
	if name == DefaultEncoding {
		return contentType, origEncoding, result
	}

	log.Printf("[DEBUG] non utf8 encoding detected, %s", name)
	conv2utf8, err := enc.NewDecoder().Bytes(content)
	if err != nil {
		log.Printf("[WARN] convert from %s to utf-8 failed, %v", name, err)
		return contentType, origEncoding, result
	}
	return contentType, origEncoding, string(conv2utf8)
}

// metaCharsets returns the media type of the first http-equiv Content-Type <meta> tag and the charset labels
// declared by <meta> tags anywhere in the page, in document order. On one tag the charset attribute comes before
// the label in its http-equiv content, as in the HTML prescan
func metaCharsets(content []byte) (mediaType string, labels []string) {
	dbody, err := goquery.NewDocumentFromReader(bytes.NewReader(content))
	if err != nil {
		return "", nil
	}
	dbody.Find("meta").Each(func(_ int, s *goquery.Selection) {
		if l := unquote(s.AttrOr("charset", "")); l != "" {
			labels = append(labels, l)
		}
		if !strings.EqualFold(s.AttrOr("http-equiv", ""), "Content-Type") {
			return
		}
		ct := s.AttrOr("content", "")
		if mt, _ := parseContentType(ct); mediaType == "" {
			mediaType = mt
		}
		if l := charsetFromMetaContent(ct); l != "" {
			labels = append(labels, l)
		}
	})
	return mediaType, labels
}

// charsetFromMetaContent extracts the charset label from a <meta http-equiv> content value the way the HTML
// prescan does: the first "charset" followed by "=", then a quoted or bare value. it accepts values
// mime.ParseMediaType rejects, such as "text/html, charset=windows-1251"
func charsetFromMetaContent(s string) string {
	const spaces = " \t\n\f\r"
	lower := []byte(s)
	for i, b := range lower {
		if 'A' <= b && b <= 'Z' {
			lower[i] = b + 'a' - 'A'
		}
	}
	for pos := 0; ; {
		i := bytes.Index(lower[pos:], []byte("charset"))
		if i < 0 {
			return ""
		}
		pos += i + len("charset")
		rest := strings.TrimLeft(s[pos:], spaces)
		if !strings.HasPrefix(rest, "=") {
			continue
		}
		rest = strings.TrimLeft(rest[1:], spaces)
		if rest == "" {
			return ""
		}
		if q := rest[0]; q == '"' || q == '\'' {
			if j := strings.IndexByte(rest[1:], q); j >= 0 {
				return rest[1 : j+1]
			}
			return ""
		}
		if j := strings.IndexAny(rest, ";"+spaces); j >= 0 {
			rest = rest[:j]
		}
		return rest
	}
}

// parseContentType splits "text/html; charset=windows-1251" into the lower-cased media type and the charset label.
// A value mime.ParseMediaType rejects still gives its first charset, read as the HTML prescan reads it
func parseContentType(value string) (mediaType, label string) {
	if strings.TrimSpace(value) == "" {
		return "", ""
	}
	mt, params, err := mime.ParseMediaType(value)
	if err != nil { // a malformed value, such as a repeated or valueless parameter: the first charset still counts
		label = charsetFromMetaContent(value)
		if i := strings.IndexAny(value, ";,"); i >= 0 {
			value = value[:i]
		}
		return strings.ToLower(strings.TrimSpace(value)), label
	}
	return mt, unquote(params["charset"])
}

// unquote trims spaces and one pair of matching quotes around a charset label. An unmatched quote stays, so a
// label such as `windows-1252'` remains unknown instead of being read as windows-1252
func unquote(label string) string {
	label = strings.TrimSpace(label)
	if len(label) >= 2 && (label[0] == '"' || label[0] == '\'') && label[len(label)-1] == label[0] {
		return strings.TrimSpace(label[1 : len(label)-1])
	}
	return label
}
