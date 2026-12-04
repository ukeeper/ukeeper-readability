package datastore

import (
	"context"
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/v2/bson"
)

const letterBytes = "abcdefghijklmnopqrstuvwxyz"

func TestRulesSave(t *testing.T) {
	rules := setupRules(t)

	t.Run("save new rule", func(t *testing.T) {
		rule := Rule{Domain: randDomain(), Content: "article p", Enabled: true}
		saved, err := rules.Save(context.Background(), rule)
		require.NoError(t, err)
		assert.Equal(t, rule.Domain, saved.Domain)
		assert.Equal(t, rule.Content, saved.Content)
		assert.True(t, saved.Enabled)
		assert.NotEqual(t, bson.NilObjectID, saved.ID)
	})

	t.Run("upsert same domain preserves id", func(t *testing.T) {
		domain := randDomain()
		rule := Rule{Domain: domain, Content: "original", Enabled: true}
		saved, err := rules.Save(context.Background(), rule)
		require.NoError(t, err)
		origID := saved.ID

		updated := Rule{Domain: domain, Content: "updated", Enabled: true}
		saved, err = rules.Save(context.Background(), updated)
		require.NoError(t, err)
		assert.Equal(t, origID, saved.ID)
		assert.Equal(t, "updated", saved.Content)
	})

	t.Run("save with all fields", func(t *testing.T) {
		rule := Rule{
			Domain:    randDomain(),
			Content:   ".post-content",
			Author:    "test-author",
			MatchURLs: []string{"/blog/*"},
			Excludes:  []string{".sidebar"},
			TestURLs:  []string{"https://example.com/test"},
			Enabled:   true,
		}
		saved, err := rules.Save(context.Background(), rule)
		require.NoError(t, err)
		assert.Equal(t, rule.Domain, saved.Domain)
		assert.Equal(t, rule.Author, saved.Author)
		assert.Equal(t, rule.MatchURLs, saved.MatchURLs)
		assert.Equal(t, rule.Excludes, saved.Excludes)
		assert.Equal(t, rule.TestURLs, saved.TestURLs)
	})

	t.Run("clearing multi-value fields overwrites stored arrays", func(t *testing.T) {
		domain := randDomain()
		saved, err := rules.Save(context.Background(), Rule{
			Domain:        domain,
			MatchURLs:     []string{"/blog/*"},
			Excludes:      []string{".sidebar"},
			TestURLs:      []string{"https://example.com/test"},
			UseCloudflare: true,
			UseArchive:    true,
			Enabled:       true,
		})
		require.NoError(t, err)
		stored, ok := rules.GetByID(context.Background(), saved.ID)
		require.True(t, ok)
		assert.True(t, stored.UseArchive, "the archive flag is stored")

		// re-save the same domain with the multi-value fields and checkbox cleared; none must persist
		_, err = rules.Save(context.Background(), Rule{Domain: domain, Content: ".body", Enabled: true})
		require.NoError(t, err)

		got, ok := rules.Get(context.Background(), "https://"+domain+"/page")
		require.True(t, ok)
		assert.Empty(t, got.MatchURLs)
		assert.Empty(t, got.Excludes)
		assert.Empty(t, got.TestURLs)
		assert.False(t, got.UseCloudflare, "unchecking the checkbox must clear the stored flag")
		assert.False(t, got.UseArchive, "unchecking the archive checkbox must clear the stored flag")
	})

	t.Run("save with canceled context", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		rule := Rule{Domain: "example.com", Enabled: true}
		_, err := rules.Save(ctx, rule)
		require.Error(t, err)
	})
}

func TestRulesSaveIfAbsent(t *testing.T) {
	rules := setupRules(t)
	ctx := context.Background()

	t.Run("new domain is stored", func(t *testing.T) {
		rule := Rule{Domain: randDomain(), Content: "div.copy", User: "openai", TestURLs: []string{"https://example.com/a"}}
		saved, err := rules.SaveIfAbsent(ctx, rule)
		require.NoError(t, err)
		assert.True(t, saved)

		var stored Rule
		require.NoError(t, rules.FindOne(ctx, bson.M{fieldDomain: rule.Domain}).Decode(&stored))
		assert.Equal(t, "div.copy", stored.Content)
		assert.Equal(t, "openai", stored.User)
		assert.False(t, stored.Enabled)
		assert.Equal(t, []string{"https://example.com/a"}, stored.TestURLs)
		assert.Equal(t, []string{}, stored.MatchURLs, "nil slices are stored as arrays")
	})

	for _, enabled := range []bool{true, false} {
		t.Run(fmt.Sprintf("existing rule is kept, enabled=%v", enabled), func(t *testing.T) {
			domain := randDomain()
			orig, err := rules.Save(ctx, Rule{Domain: domain, Content: "original", Author: "me", Enabled: enabled})
			require.NoError(t, err)

			saved, err := rules.SaveIfAbsent(ctx, Rule{Domain: domain, Content: "suggested", User: "openai"})
			require.NoError(t, err)
			assert.False(t, saved)

			var stored []Rule
			cursor, err := rules.Find(ctx, bson.M{fieldDomain: domain})
			require.NoError(t, err)
			require.NoError(t, cursor.All(ctx, &stored))
			require.Len(t, stored, 1)
			assert.Equal(t, orig.ID, stored[0].ID)
			assert.Equal(t, "original", stored[0].Content)
			assert.Equal(t, "me", stored[0].Author)
			assert.Equal(t, enabled, stored[0].Enabled)
		})
	}
}

func TestRulesGet(t *testing.T) {
	rules := setupRules(t)

	t.Run("get existing enabled rule by url", func(t *testing.T) {
		domain := randDomain()
		rule := Rule{Domain: domain, Content: "article", Enabled: true}
		_, err := rules.Save(context.Background(), rule)
		require.NoError(t, err)

		found, ok := rules.Get(context.Background(), "https://"+domain+"/some/path")
		assert.True(t, ok)
		assert.Equal(t, domain, found.Domain)
		assert.Equal(t, "article", found.Content)
	})

	t.Run("match urls limit the rule to matching urls", func(t *testing.T) {
		domain := randDomain()
		_, err := rules.Save(context.Background(), Rule{Domain: domain, Content: "article", Enabled: true,
			MatchURLs: []string{"/blog/", " /notes/\r"}})
		require.NoError(t, err)

		_, ok := rules.Get(context.Background(), "https://"+domain+"/blog/post")
		assert.True(t, ok, "first entry")
		_, ok = rules.Get(context.Background(), "https://"+domain+"/notes/1")
		assert.True(t, ok, "entry with surrounding whitespace")
		_, ok = rules.Get(context.Background(), "https://"+domain+"/news/item")
		assert.False(t, ok, "url matching no entry")
	})

	t.Run("blank match urls match every url", func(t *testing.T) {
		domain := randDomain()
		_, err := rules.Save(context.Background(), Rule{Domain: domain, Content: "article", Enabled: true, MatchURLs: []string{""}})
		require.NoError(t, err)

		_, ok := rules.Get(context.Background(), "https://"+domain+"/any/path")
		assert.True(t, ok)
	})

	t.Run("disabled rule not found", func(t *testing.T) {
		domain := randDomain()
		rule := Rule{Domain: domain, Content: "article", Enabled: true}
		saved, err := rules.Save(context.Background(), rule)
		require.NoError(t, err)
		err = rules.Disable(context.Background(), saved.ID)
		require.NoError(t, err)

		_, ok := rules.Get(context.Background(), "https://"+domain+"/page")
		assert.False(t, ok)
	})

	t.Run("non-existing domain", func(t *testing.T) {
		found, ok := rules.Get(context.Background(), "https://nonexistent-domain-xyz.com/page")
		assert.False(t, ok)
		assert.Empty(t, found.Domain)
	})

	t.Run("invalid url", func(t *testing.T) {
		found, ok := rules.Get(context.Background(), "http://user^:passwo^rd@foo.com/")
		assert.False(t, ok)
		assert.Empty(t, found)
	})

	t.Run("canceled context", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, ok := rules.Get(ctx, "https://example.com")
		assert.False(t, ok)
	})
}

func TestRuleMatchesURL(t *testing.T) {
	tests := []struct {
		name      string
		matchURLs []string
		url       string
		want      bool
	}{
		{name: "no match urls", url: "https://example.com/a", want: true},
		{name: "empty list", matchURLs: []string{}, url: "https://example.com/a", want: true},
		{name: "blank entries only", matchURLs: []string{"", " ", "\r"}, url: "https://example.com/a", want: true},
		{name: "substring match", matchURLs: []string{"/blog/"}, url: "https://example.com/blog/a", want: true},
		{name: "no match", matchURLs: []string{"/blog/"}, url: "https://example.com/news/a", want: false},
		{name: "blank entry beside a real one doesn't widen it", matchURLs: []string{"", "/blog/"}, url: "https://example.com/news/a", want: false},
		{name: "second entry matches", matchURLs: []string{"/blog/", "?id="}, url: "https://example.com/page?id=7", want: true},
		{name: "entry trimmed", matchURLs: []string{" /blog/\r"}, url: "https://example.com/blog/a", want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, Rule{MatchURLs: tt.matchURLs}.MatchesURL(tt.url))
		})
	}
}

func TestRulesGetByID(t *testing.T) {
	rules := setupRules(t)

	t.Run("existing rule", func(t *testing.T) {
		rule := Rule{Domain: randDomain(), Content: "article", Enabled: true}
		saved, err := rules.Save(context.Background(), rule)
		require.NoError(t, err)

		found, ok := rules.GetByID(context.Background(), saved.ID)
		assert.True(t, ok)
		assert.Equal(t, saved.ID, found.ID)
		assert.Equal(t, rule.Domain, found.Domain)
	})

	t.Run("non-existing id", func(t *testing.T) {
		_, ok := rules.GetByID(context.Background(), bson.NewObjectID())
		assert.False(t, ok)
	})

	t.Run("nil object id", func(t *testing.T) {
		_, ok := rules.GetByID(context.Background(), bson.NilObjectID)
		assert.False(t, ok)
	})
}

func TestRulesDisable(t *testing.T) {
	rules := setupRules(t)

	t.Run("disable existing rule", func(t *testing.T) {
		rule := Rule{Domain: randDomain(), Enabled: true}
		saved, err := rules.Save(context.Background(), rule)
		require.NoError(t, err)
		assert.True(t, saved.Enabled)

		err = rules.Disable(context.Background(), saved.ID)
		require.NoError(t, err)

		found, ok := rules.GetByID(context.Background(), saved.ID)
		assert.True(t, ok)
		assert.False(t, found.Enabled)
	})

	t.Run("disable non-existing id does not error", func(t *testing.T) {
		err := rules.Disable(context.Background(), bson.NewObjectID())
		require.NoError(t, err) // mongo UpdateOne with no match is not an error
	})
}

func TestRulesAll(t *testing.T) {
	rules := setupRules(t)

	t.Run("returns all rules including disabled", func(t *testing.T) {
		domain1 := randDomain()
		domain2 := randDomain()
		_, err := rules.Save(context.Background(), Rule{Domain: domain1, Content: "a", Enabled: true})
		require.NoError(t, err)
		saved2, err := rules.Save(context.Background(), Rule{Domain: domain2, Content: "b", Enabled: true})
		require.NoError(t, err)
		err = rules.Disable(context.Background(), saved2.ID)
		require.NoError(t, err)

		all := rules.All(context.Background())
		assert.GreaterOrEqual(t, len(all), 2)

		var foundEnabled, foundDisabled bool
		for _, r := range all {
			if r.Domain == domain1 {
				foundEnabled = true
				assert.True(t, r.Enabled)
			}
			if r.Domain == domain2 {
				foundDisabled = true
				assert.False(t, r.Enabled)
			}
		}
		assert.True(t, foundEnabled, "enabled rule should be in All()")
		assert.True(t, foundDisabled, "disabled rule should be in All()")
	})

	t.Run("canceled context returns empty", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		all := rules.All(ctx)
		assert.Empty(t, all)
	})
}

func TestRuleString(t *testing.T) {
	rule := Rule{
		ID:      bson.NewObjectID(),
		Domain:  "example.com",
		Content: ".article",
		Enabled: true,
	}
	s := rule.String()
	assert.Contains(t, s, "example.com")
	assert.Contains(t, s, ".article")
	assert.Contains(t, s, "enabled=true")
}

func setupRules(t *testing.T) RulesDAO {
	t.Helper()
	server, err := New(mongoURI, testDBName(), 0)
	require.NoError(t, err)
	stores := server.GetStores()
	return stores.Rules
}

func randDomain() string {
	return randStringBytesRmndr(20) + ".com"
}

func randStringBytesRmndr(n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = letterBytes[rand.Int64()%int64(len(letterBytes))]
	}
	return string(b)
}
