package extractor

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ukeeper/ukeeper-readability/datastore"
	"github.com/ukeeper/ukeeper-readability/extractor/mocks"
)

const discourseTopicURL = "https://forum.example.org/t/testing-the-converter-with-a-topic/100"

func TestDiscourseExtract(t *testing.T) {
	topic, err := os.ReadFile("testdata/sites/discourse/topic.html")
	require.NoError(t, err)
	crawler := strings.NewReplacer(`<noscript data-path="/t/testing-the-converter-with-a-topic/100">`, "", "</footer>\n\n    </noscript>", "</footer>").
		Replace(string(topic))
	require.NotContains(t, crawler, "data-path")

	for name, body := range map[string]string{"topic inside noscript": string(topic), "topic as a crawler gets it": crawler} {
		t.Run(name, func(t *testing.T) {
			lr := UReadability{TimeOut: time.Second, SnippetSize: 200}
			res, err := lr.ExtractHTML(context.Background(), discourseTopicURL, body)
			require.NoError(t, err)
			assert.Equal(t, "site:discourse", res.Parser)
			assert.Equal(t, "Testing the converter with a topic", res.Title)
			assert.Equal(t, "2026-11-08T09:56:38Z", res.DatePublished.UTC().Format(time.RFC3339),
				"the day of the opening post, not of its last edit as a wiki")
			assert.Equal(t, "zoe · 8 Nov 2026 The opening post asks how a topic is read. A section It has a picture: x := 1 "+
				"Replies amy · 8 Nov 2026 The first reply :tada: is short. bob · 9 Nov 2026 zoe: The opening post asks how a topic is read. "+
				"The second reply quotes the opening post and names @amy. example.com A linked story What the story says. "+
				"eve · 10 Nov 2026 A reply without microdata, with a checklist, a video and a poll. [x] shipped [ ] planned Video Tabs Spaces More replies on the forum", res.Content)
			assert.Contains(t, res.Rich, `<a href="https://forum.example.org/u/amy">@amy</a>`)
			assert.Contains(t, res.Rich, `<a href="https://forum.example.org/t/testing-the-converter-with-a-topic/100?page=2">`)
			assert.Contains(t, res.Rich, `<a href="https://forum.example.org/uploads/default/original/1X/demo.mp4">Video</a>`)
			assert.Equal(t, 2, strings.Count(res.Rich, "<img"), "a picture and a poster, without avatars, emoji and site icons")
		})
	}
}

func TestDiscourseLeavesOtherPages(t *testing.T) {
	topic, err := os.ReadFile("testdata/sites/discourse/topic.html")
	require.NoError(t, err)
	const generator = `<meta name="generator" content="Discourse 2027.1.0-latest - https://github.com/discourse/discourse">`
	drawn := `<div class="topic-post regular"><article id="post_1" data-post-id="9"><div class="cooked"><p>` +
		strings.Repeat("The topic the reader moved on to. ", 20) + `</p></div></article></div>`

	tests := []struct {
		name, body, parser, content string
	}{
		{name: "a script has drawn another topic", parser: "readeck",
			body:    strings.Replace(string(topic), "<section id='main'>", "<section id='main'>"+drawn, 1),
			content: strings.TrimSpace(strings.Repeat("The topic the reader moved on to. ", 20))},
		{name: "a list of topics", parser: "media-only", body: `<html><head>` + generator + `</head><body><noscript>` +
			`<table class='topic-list'><tr><td><a href="/t/a/1">A topic</a></td></tr></table></noscript></body></html>`},
		{name: "a note to turn on JavaScript", parser: "media-only",
			body: `<html><head><title>App</title></head><body><noscript><p>` +
				strings.Repeat("Please enable JavaScript to continue using this application. ", 10) + `</p></noscript><div id="root"></div></body></html>`},
		{name: "a note to turn on JavaScript on a forum", parser: "media-only",
			body: `<html><head>` + generator + `</head><body><noscript><p>` +
				strings.Repeat("Please enable JavaScript to continue using this forum. ", 10) + `</p></noscript></body></html>`},
		{name: "the same markup without the generator", parser: "media-only",
			body: strings.Replace(string(topic), `name="generator"`, `name="other"`, 1)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lr := UReadability{TimeOut: time.Second, SnippetSize: 200}
			res, err := lr.ExtractHTML(context.Background(), discourseTopicURL, tt.body)
			require.NoError(t, err)
			assert.Equal(t, tt.parser, res.Parser)
			assert.Equal(t, tt.content, res.Content)
		})
	}
}

func TestDiscourseRule(t *testing.T) {
	topic, err := os.ReadFile("testdata/sites/discourse/topic.html")
	require.NoError(t, err)
	page := strings.Replace(string(topic), "<section id='main'>", "<section id='main'><p class='notice'>A notice.</p>", 1)
	for selector, parser := range map[string]string{".notice": "rule", ".no-such-class": "site:discourse"} {
		t.Run(parser, func(t *testing.T) {
			lr := UReadability{TimeOut: time.Second, SnippetSize: 200, Rules: &mocks.RulesMock{
				GetFunc: func(context.Context, string) (datastore.Rule, bool) {
					return datastore.Rule{Domain: "forum.example.org", Content: selector, Enabled: true}, true
				}}}
			res, err := lr.ExtractHTML(context.Background(), discourseTopicURL, page)
			require.NoError(t, err)
			assert.Equal(t, parser, res.Parser)
		})
	}
}

func TestDiscourseEditedPostBefore28(t *testing.T) {
	page := `<html><head><meta name="generator" content="Discourse 2.7.0 - https://github.com/discourse/discourse"></head><body>` +
		`<div class="topic-body crawler-post"><div class="crawler-post-meta"><span class="creator"><a href="/u/ann"><span itemprop="name">ann</span></a></span>` +
		`<meta itemprop="datePublished" content="2019-01-02T10:00:00Z"><time itemprop="dateModified" datetime="2021-06-07T10:00:00Z"></time>` +
		`<span itemprop="position">1</span></div><div class="post"><p>The text.</p></div></div></body></html>`
	article, _, ok := discourse{}.article(page, discourseTopicURL)
	require.True(t, ok)
	assert.Contains(t, article, "<p>ann · 2 Jan 2019</p><p>The text.</p>")
}

func TestDiscourseNestedPosts(t *testing.T) {
	const depth = 50
	page := `<html><head><meta name="generator" content="Discourse 2027.1.0-latest"></head><body>` +
		strings.Repeat(`<div class="crawler-post"><div class="post">`, depth) + "The text." + strings.Repeat("</div></div>", depth) + `</body></html>`
	article, _, ok := discourse{}.article(page, discourseTopicURL)
	require.True(t, ok)
	assert.Equal(t, 1, strings.Count(article, "The text."))
}
