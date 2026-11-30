package extractor

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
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
		{name: "short text", text: "hello", want: "hello ..."},
		{name: "truncates at word boundary", text: "hello world this is a long text", want: "hello world this is ..."},
		{name: "replaces newlines", text: "hello\nworld this is longer text", want: "hello world this is ..."},
		{name: "empty", text: "", want: " ..."},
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

	t.Run("utf8 content", func(t *testing.T) {
		ct, enc, body := lr.toUtf8([]byte("<html><body>hello</body></html>"), http.Header{})
		assert.Equal(t, "text/html", ct)
		assert.Equal(t, "utf-8", enc)
		assert.Contains(t, body, "hello")
	})

	t.Run("content type from header", func(t *testing.T) {
		h := http.Header{}
		h.Set("Content-Type", "text/html; charset=utf-8")
		ct, enc, body := lr.toUtf8([]byte("<html><body>hello</body></html>"), h)
		assert.Equal(t, "text/html", ct)
		assert.Equal(t, "utf-8", enc)
		assert.Contains(t, body, "hello")
	})

	t.Run("encoding from meta tag", func(t *testing.T) {
		html := `<html><head><meta http-equiv="Content-Type" content="text/html; charset=windows-1251"></head><body>hello</body></html>`
		ct, enc, _ := lr.toUtf8([]byte(html), http.Header{})
		assert.Equal(t, "text/html", ct)
		assert.Equal(t, "windows-1251", enc)
	})

	t.Run("non-utf8 conversion", func(t *testing.T) {
		h := http.Header{}
		h.Set("Content-Type", "text/html; charset=windows-1251")
		ct, enc, _ := lr.toUtf8([]byte("<html><body>hello</body></html>"), h)
		assert.Equal(t, "text/html", ct)
		assert.Equal(t, "windows-1251", enc)
	})

	t.Run("unknown charset falls back", func(t *testing.T) {
		h := http.Header{}
		h.Set("Content-Type", "text/html; charset=unknown-xyz")
		ct, enc, body := lr.toUtf8([]byte("<html><body>hello</body></html>"), h)
		assert.Equal(t, "text/html", ct)
		assert.Equal(t, "unknown-xyz", enc)
		assert.Contains(t, body, "hello")
	})
}
