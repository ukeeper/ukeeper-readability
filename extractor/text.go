package extractor

import (
	"io"
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"

	log "github.com/go-pkgz/lgr"

	"github.com/PuerkitoBio/goquery"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
	"golang.org/x/net/html/charset"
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

// get snippet from clean text content
func (f *UReadability) getSnippet(cleanText string) string {
	cleanText = strings.ReplaceAll(cleanText, "\n", " ")
	size := min(len([]rune(cleanText)), f.SnippetSize)
	snippet := []rune(cleanText)[:size]
	// go back in snippet and found first space
	for i := len(snippet) - 1; i >= 0; i-- {
		if snippet[i] == ' ' {
			snippet = snippet[:i]
			break
		}
	}
	return string(snippet) + " ..."
}

// detect encoding, content type and convert content to utf8
func (f *UReadability) toUtf8(content []byte, header http.Header) (contentType, origEncoding, result string) {
	getContentTypeAndEncoding := func(str string) (contentType, encoding string) { // from "text/html; charset=windows-1251"
		elems := strings.Split(str, ";")
		contentType = strings.TrimSpace(elems[0])
		if len(elems) > 1 && strings.Contains(elems[1], "charset=") {
			encoding = strings.TrimPrefix(strings.TrimSpace(elems[1]), "charset=")
		}
		return contentType, encoding
	}

	body := string(content)

	result = body
	contentType = DefaultContentType
	origEncoding = DefaultEncoding

	if h := header.Get("Content-Type"); h != "" {
		contentType, origEncoding = getContentTypeAndEncoding(h)
	}

	dbody, err := goquery.NewDocumentFromReader(strings.NewReader(body))
	if err != nil {
		return contentType, origEncoding, result
	}

	dbody.Find("head meta").Each(func(_ int, s *goquery.Selection) {
		if strings.EqualFold(s.AttrOr("http-equiv", ""), "Content-Type") {
			contentTypeStr := s.AttrOr("content", "")
			contentType, origEncoding = getContentTypeAndEncoding(contentTypeStr)
		}
	})

	if origEncoding != "utf-8" {
		log.Printf("[DEBUG] non utf8 encoding detected, %s", origEncoding)
		rr, err := charset.NewReader(strings.NewReader(body), origEncoding)
		if err != nil {
			log.Printf("[WARN] charset reader failed, %v", err)
			return contentType, origEncoding, result
		}
		conv2utf8, err := io.ReadAll(rr)
		if err != nil {
			log.Printf("[WARN] convert to utf-8 failed, %v", err)
			return contentType, origEncoding, result
		}
		result = string(conv2utf8)
	}

	return contentType, origEncoding, result
}
