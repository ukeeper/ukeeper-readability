package extractor

import (
	"io"
	"net/http"
	"slices"
	"strings"

	log "github.com/go-pkgz/lgr"

	"github.com/PuerkitoBio/goquery"
	"github.com/kennygrant/sanitize"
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
	cleanText := sanitize.HTML(content)
	cleanText = strings.Replace(cleanText, title, "", 1) // get rid of title in snippet
	cleanText = strings.ReplaceAll(cleanText, "\t", " ")
	cleanText = strings.TrimSpace(cleanText)

	// replace multiple spaces by one space
	cleanText = reSpaces.ReplaceAllString(cleanText, " ")

	// fix joined sentences due lack of \n
	matches := reDot.FindAllStringSubmatch(cleanText, -1)
	for _, m := range matches {
		src := m[0]
		dst := strings.Replace(src, ".", ". ", 1)
		cleanText = strings.Replace(cleanText, src, dst, 1)
	}
	return cleanText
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
