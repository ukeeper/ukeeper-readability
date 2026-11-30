package extractor

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ukeeper/ukeeper-readability/datastore"
)

func TestExtractWithSelectorExcludes(t *testing.T) {
	const page = `<html><body><article><p>first</p><div class="t-meta">by someone</div><footer>share</footer></article>` +
		`<article><p>second</p><footer>share again</footer></article><footer>site footer</footer></body></html>`

	tests := []struct {
		name     string
		excludes []string
		want     string
	}{
		{name: "no excludes", want: "<p>first</p><div class=\"t-meta\">by someone</div><footer>share</footer>\n<p>second</p><footer>share again</footer>"},
		{name: "blank excludes change nothing", excludes: []string{"", " "},
			want: "<p>first</p><div class=\"t-meta\">by someone</div><footer>share</footer>\n<p>second</p><footer>share again</footer>"},
		{name: "one exclude", excludes: []string{".t-meta"}, want: "<p>first</p><footer>share</footer>\n<p>second</p><footer>share again</footer>"},
		{name: "every match loses its excludes", excludes: []string{".t-meta", "footer", ""}, want: "<p>first</p>\n<p>second</p>"},
		{name: "exclude padded with spaces the selector parser keeps", excludes: []string{"\u00a0footer\v"},
			want: "<p>first</p><div class=\"t-meta\">by someone</div>\n<p>second</p>"},
		{name: "excludes match the page as it is", excludes: []string{".t-meta", "p:first-child + footer"},
			want: "<p>first</p><footer>share</footer>\n<p>second</p>"}, // removing .t-meta first would also expose the first footer
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := extractWithSelector(page, "article", tt.excludes)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestExtractWithSelectorNestedMatchInExcluded(t *testing.T) {
	const page = `<html><body><div class="post"><p>Main</p><aside class="related"><div class="post"><p>Promo</p></div></aside>` +
		`</div></body></html>`
	got, err := extractWithSelector(page, ".post", []string{".related"})
	require.NoError(t, err)
	assert.Equal(t, "<p>Main</p>", got)
}

func TestGetContentCustomExcludes(t *testing.T) {
	const page = `<html><head><title>Post</title></head><body><div class="post"><p>The article text.</p>` +
		`<div class="wp-embedded-content">Related: another post</div></div></body></html>`
	lr := UReadability{TimeOut: 30 * time.Second, SnippetSize: 200}
	rule := &datastore.Rule{Content: ".post", Excludes: []string{".wp-embedded-content"}}

	content, rich, err := lr.getContent(context.Background(), page, "https://techcrunch.com/post", rule)
	require.NoError(t, err)
	assert.Equal(t, "<p>The article text.</p>", rich)
	assert.Equal(t, rich, content)
	assert.Equal(t, "The article text.", lr.getText(content, "Post"))
}
