package extractor

import (
	"bytes"
	"mime"
	"net/http"
	"slices"
	"strings"

	log "github.com/go-pkgz/lgr"

	"github.com/PuerkitoBio/goquery"
	"github.com/kennygrant/sanitize"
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
