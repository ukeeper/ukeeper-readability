package extractor

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/text/encoding/charmap"
)

func TestGetText(t *testing.T) {
	lr := UReadability{SnippetSize: 200}

	tests := []struct {
		name    string
		content string
		title   string
		want    string
	}{
		{name: "simple html", content: "<p>hello world</p>", title: "", want: "hello world"},
		{name: "removes title", content: "<p>My Title some text</p>", title: "My Title", want: "some text"},
		{name: "collapses whitespace", content: "<p>hello    world</p>", title: "", want: "hello world"},
		{name: "trims tabs", content: "<p>\thello\tworld</p>", title: "", want: "hello world"},
		{name: "fixes joined sentences", content: "<p>first sentence.Second sentence</p>", title: "", want: "first sentence. Second sentence"},
		{name: "empty content", content: "", title: "", want: ""},
		{name: "line break inside a paragraph separates words", content: "<p>the notable\nchanges</p>", want: "the notable changes"},
		{name: "block elements separate text", content: "<h2>Heading</h2><p>Body</p><ul><li>one</li><li>two</li></ul>",
			want: "Heading Body one two"},
		{name: "inline elements keep words whole", content: "<p>un<em>believ</em>able <a href=\"/x\">link</a>.</p>",
			want: "unbelievable link."},
		{name: "script, style and noscript bodies dropped",
			content: "<div><script type=\"application/json\">{\"payload\":{\"a\":1}}</script><style>p{color:red}</style>" +
				"<noscript><img src=\"x.png\"></noscript><p>text</p></div>", want: "text"},
		{name: "domain and file names keep their dot", content: "<p>see github.com, README.md and Node.js</p>",
			want: "see github.com, README.md and Node.js"},
		{name: "entities decoded", content: "<p>a &amp; b &lt;c&gt; &quot;d&quot;</p>", want: "a & b <c> \"d\""},
		{name: "plain text with angle brackets kept", content: "if a < b and c > d then",
			want: "if a < b and c > d then"},
		{name: "title removed only as whole words", content: "<p>Google announced Go and Go is fun</p>", title: " Go ",
			want: "Google announced and Go is fun"},
		{name: "combining mark keeps the word whole", content: "<p>कला पर चर्चा</p>", title: " कल ", want: "कला पर चर्चा"},
		{name: "contraction and hyphenated word kept whole", content: "<p>Can’t sign in, can't log in, Can-do</p>", title: " Can ",
			want: "Can’t sign in, can't log in, Can-do"},
		{name: "title at the start removed", content: "<h1>Go 1.25</h1><p>Released today</p>", title: "Go 1.25", want: "Released today"},
		{name: "legend separated from the fieldset text", content: "<fieldset><legend>Delivery</legend>Tomorrow</fieldset>",
			want: "Delivery Tomorrow"},
		{name: "whole document", content: "<html><head><title>T</title></head><body><p>one</p><p>two</p></body></html>",
			want: "one two"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := lr.getText(tt.content, tt.title)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestGetSnippet(t *testing.T) {
	lr := UReadability{SnippetSize: 20}

	tests := []struct {
		name string
		text string
		want string
	}{
		{name: "short text", text: "hello", want: "hello"},
		{name: "short text keeps last word", text: "Короткий текст без", want: "Короткий текст без"},
		{name: "exactly the limit", text: "hello world this is!", want: "hello world this is!"},
		{name: "truncates at word boundary", text: "hello world this is a long text", want: "hello world this is ..."},
		{name: "replaces newlines", text: "hello\nworld this is longer text", want: "hello world this is ..."},
		{name: "cyrillic counted in runes", text: "раз два три четыре пять шесть", want: "раз два три четыре ..."},
		{name: "empty", text: "", want: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := lr.getSnippet(tt.text)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestToUtf8(t *testing.T) {
	lr := UReadability{}

	cp1251 := func(s string) string {
		b, err := charmap.Windows1251.NewEncoder().String(s)
		require.NoError(t, err)
		return b
	}
	const text = "Привет мир"

	tests := []struct {
		name     string
		header   string
		body     string
		wantCT   string
		wantEnc  string
		wantBody string // substring the converted body must contain
		same     bool   // the body must come back byte for byte
	}{
		{name: "ascii without declaration", body: "<html><body>hello</body></html>",
			wantCT: "text/html", wantEnc: "utf-8", same: true},
		{name: "utf-8 without declaration is kept", body: "<html><body><p>" + text + "</p></body></html>",
			wantCT: "text/html", wantEnc: "utf-8", same: true},
		{name: "header charset utf-8", header: "text/html; charset=utf-8", body: "<html><body>hello</body></html>",
			wantCT: "text/html", wantEnc: "utf-8", wantBody: "hello"},
		{name: "upper-case header charset utf-8 without meta", header: "text/html; charset=UTF-8",
			body: "<html><body><p>" + text + "</p></body></html>", wantCT: "text/html", wantEnc: "utf-8", wantBody: "<p>" + text + "</p>"},
		{name: "header-only windows-1251", header: "text/html; charset=windows-1251",
			body: "<html><body><p>" + cp1251(text) + "</p></body></html>", wantCT: "text/html", wantEnc: "windows-1251", wantBody: "<p>" + text + "</p>"},
		{name: "header alias cp1251 reported by canonical name", header: "Text/HTML; Charset=\"cp1251\"",
			body: "<html><body><p>" + cp1251(text) + "</p></body></html>", wantCT: "text/html", wantEnc: "windows-1251", wantBody: "<p>" + text + "</p>"},
		{name: "http-equiv meta windows-1251",
			body:   `<html><head><meta http-equiv="Content-Type" content="text/html; charset=windows-1251"></head><body><p>` + cp1251(text) + `</p></body></html>`,
			wantCT: "text/html", wantEnc: "windows-1251", wantBody: "<p>" + text + "</p>"},
		{name: "html5 meta charset windows-1251",
			body:   `<html><head><meta charset="windows-1251"></head><body><p>` + cp1251(text) + `</p></body></html>`,
			wantCT: "text/html", wantEnc: "windows-1251", wantBody: "<p>" + text + "</p>"},
		{name: "header wins over meta", header: "text/html; charset=windows-1251",
			body:   `<html><head><meta charset="utf-8"></head><body><p>` + cp1251(text) + `</p></body></html>`,
			wantCT: "text/html", wantEnc: "windows-1251", wantBody: "<p>" + text + "</p>"},
		{name: "meta utf-16 treated as utf-8",
			body:   `<html><head><meta charset="utf-16"></head><body><p>` + text + `</p></body></html>`,
			wantCT: "text/html", wantEnc: "utf-8", wantBody: "<p>" + text + "</p>"},
		{name: "undeclared utf-8 after the first kilobyte is kept", header: "text/html",
			body:   "<html><head><!--" + strings.Repeat("x", 1100) + "--></head><body><p>" + text + "</p></body></html>",
			wantCT: "text/html", wantEnc: "utf-8", same: true},
		{name: "upper-case header utf-8 with cyrillic after the first kilobyte", header: "text/html; charset=UTF-8",
			body:   "<html><head><!--" + strings.Repeat("x", 1100) + "--></head><body><p>" + text + "</p></body></html>",
			wantCT: "text/html", wantEnc: "utf-8", same: true},
		{name: "header utf-8 wins over meta windows-1251", header: "text/html; charset=utf-8",
			body:   `<html><head><meta http-equiv="Content-Type" content="text/html; charset=windows-1251"></head><body><p>` + text + `</p></body></html>`,
			wantCT: "text/html", wantEnc: "utf-8", wantBody: "<p>" + text + "</p>"},
		{name: "unknown charset keeps body", header: "text/html; charset=unknown-xyz", body: "<html><body>hello \x80\xff</body></html>",
			wantCT: "text/html", wantEnc: "unknown-xyz", same: true},
		{name: "undeclared windows-1251 is kept", body: "<html><body><p>" + cp1251(text) + "</p></body></html>",
			wantCT: "text/html", wantEnc: "utf-8", same: true},
		{name: "meta iso-8859-1 decoded as windows-1252",
			body:   "<html><head><meta charset=\"iso-8859-1\"></head><body><p>caf\xe9</p></body></html>",
			wantCT: "text/html", wantEnc: "windows-1252", wantBody: "<p>café</p>"},
		{name: "quoted label in http-equiv content",
			body:   `<html><head><meta http-equiv="Content-Type" content="text/html; charset='windows-1251'"></head><body><p>` + cp1251(text) + `</p></body></html>`,
			wantCT: "text/html", wantEnc: "windows-1251", wantBody: "<p>" + text + "</p>"},
		{name: "malformed http-equiv content",
			body:   `<html><head><meta http-equiv="Content-Type" content="text/html, charset=windows-1251"></head><body><p>` + cp1251(text) + `</p></body></html>`,
			wantCT: "text/html", wantEnc: "windows-1251", wantBody: "<p>" + text + "</p>"},
		{name: "malformed http-equiv content declaring iso-8859-1",
			body:   `<html><head><meta http-equiv="Content-Type" content="text/html, charset=iso-8859-1"></head><body><p>caf` + "\xe9" + `</p></body></html>`,
			wantCT: "text/html", wantEnc: "windows-1252", wantBody: "<p>café</p>"},
		{name: "meta moved to the body by the parser",
			body:   `<html><head><img src="pixel.gif"><meta charset="windows-1251"></head><body><p>` + cp1251(text) + `</p></body></html>`,
			wantCT: "text/html", wantEnc: "windows-1251", wantBody: "<p>" + text + "</p>"},
		{name: "charset attribute beside http-equiv without charset",
			body:   `<html><head><meta http-equiv="Content-Type" content="text/html" charset="windows-1251"></head><body><p>` + cp1251(text) + `</p></body></html>`,
			wantCT: "text/html", wantEnc: "windows-1251", wantBody: "<p>" + text + "</p>"},
		{name: "unknown meta label before a known one",
			body:   `<html><head><meta charset="win-1251"><meta http-equiv="Content-Type" content="text/html; charset=windows-1251"></head><body><p>` + cp1251(text) + `</p></body></html>`,
			wantCT: "text/html", wantEnc: "windows-1251", wantBody: "<p>" + text + "</p>"},
		{name: "unknown http-equiv label before a known meta charset",
			body:   `<html><head><meta http-equiv="Content-Type" content="text/html; charset=cp-1251"><meta charset="windows-1251"></head><body><p>` + cp1251(text) + `</p></body></html>`,
			wantCT: "text/html", wantEnc: "windows-1251", wantBody: "<p>" + text + "</p>"},
		{name: "unknown meta label only is reported, body kept",
			body:   `<html><head><meta charset="unknown-xyz"></head><body><p>` + cp1251(text) + `</p></body></html>`,
			wantCT: "text/html", wantEnc: "unknown-xyz", same: true},
		{name: "charset attribute wins over http-equiv content on the same tag",
			body:   `<html><head><meta charset="windows-1251" http-equiv="Content-Type" content="text/html; charset=iso-8859-1"></head><body><p>` + cp1251(text) + `</p></body></html>`,
			wantCT: "text/html", wantEnc: "windows-1251", wantBody: "<p>" + text + "</p>"},
		{name: "single-quoted header charset", header: "text/html; charset='windows-1251'",
			body: "<html><body><p>" + cp1251(text) + "</p></body></html>", wantCT: "text/html", wantEnc: "windows-1251", wantBody: "<p>" + text + "</p>"},
		{name: "unmatched quote leaves the header label unknown, meta decides", header: "text/html; charset=windows-1252'",
			body:   `<html><head><meta charset="utf-8"></head><body><p>` + text + `</p></body></html>`,
			wantCT: "text/html", wantEnc: "utf-8", same: true},
		{name: "meta charset in single quotes inside double quotes", body: `<html><head><meta charset="'windows-1251'"></head><body><p>` + cp1251(text) + `</p></body></html>`,
			wantCT: "text/html", wantEnc: "windows-1251", wantBody: "<p>" + text + "</p>"},
		{name: "unmatched quote leaves a meta label unknown, the next meta decides",
			body:   `<html><head><meta charset="windows-1252'"><meta charset="utf-8"></head><body><p>` + text + `</p></body></html>`,
			wantCT: "text/html", wantEnc: "utf-8", same: true},
		{name: "repeated header charset that mime rejects", header: "text/html; charset=windows-1251; charset=Windows-1251",
			body: "<html><body><p>" + cp1251(text) + "</p></body></html>", wantCT: "text/html", wantEnc: "windows-1251", wantBody: "<p>" + text + "</p>"},
		{name: "valueless header parameter after the charset", header: "text/html; charset=windows-1251; foo",
			body: "<html><body><p>" + cp1251(text) + "</p></body></html>", wantCT: "text/html", wantEnc: "windows-1251", wantBody: "<p>" + text + "</p>"},
		{name: "meta after the first kilobyte moved to the body by the parser",
			body:   "<html><head><!--" + strings.Repeat("x", 1100) + `--><img src="pixel.gif"><meta charset="windows-1251"></head><body><p>` + cp1251(text) + "</p></body></html>",
			wantCT: "text/html", wantEnc: "windows-1251", wantBody: "<p>" + text + "</p>"},
		{name: "meta after the first kilobyte",
			body:   "<html><head><!--" + strings.Repeat("x", 1100) + `--><meta charset="windows-1251"></head><body><p>` + cp1251(text) + "</p></body></html>",
			wantCT: "text/html", wantEnc: "windows-1251", wantBody: "<p>" + text + "</p>"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := http.Header{}
			if tt.header != "" {
				h.Set("Content-Type", tt.header)
			}
			ct, enc, body := lr.toUtf8([]byte(tt.body), h)
			assert.Equal(t, tt.wantCT, ct)
			assert.Equal(t, tt.wantEnc, enc)
			if tt.same {
				assert.Equal(t, tt.body, body)
				return
			}
			assert.Contains(t, body, tt.wantBody)
		})
	}
}
