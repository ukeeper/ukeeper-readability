package datastore

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	log "github.com/go-pkgz/lgr"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// mongo field names and operators reused across queries
const (
	fieldDomain    = "domain"
	fieldEnabled   = "enabled"
	fieldID        = "_id"
	fieldExpiresAt = "expires_at"
	opSet          = "$set"
	opSetOnInsert  = "$setOnInsert"
)

// RulesDAO data-access obj for custom parsing rules, implements Rules
type RulesDAO struct {
	*mongo.Collection
}

// Rule record, entry in mongo
type Rule struct {
	ID     bson.ObjectID `json:"id" bson:"_id,omitempty"`
	Domain string        `json:"domain"`
	// bson tags for the form-editable fields below deliberately omit "omitempty": Save does a $set
	// of the whole struct, so a zero value (empty slice, false checkbox) must overwrite and clear
	// the stored value rather than be dropped, leaving it stuck at its previous non-zero state.
	MatchURLs     []string `json:"match_url,omitempty" bson:"match_urls"`
	Content       string   `json:"content"`
	Author        string   `json:"author,omitempty" bson:"author,omitempty"`
	TS            string   `json:"ts,omitempty" bson:"ts,omitempty"` // ts of original article
	Excludes      []string `json:"excludes,omitempty" bson:"excludes"`
	TestURLs      []string `json:"test_urls,omitempty" bson:"test_urls"`
	User          string   `json:"user"`
	Enabled       bool     `json:"enabled"`
	UseCloudflare bool     `json:"use_cloudflare,omitempty" bson:"use_cloudflare"` // route fetch via Cloudflare Browser Rendering
	UseArchive    bool     `json:"use_archive,omitempty" bson:"use_archive"`       // fetch the newest Wayback Machine copy instead of the page
}

// Get rule by url. Checks if found in mongo, matching by domain
func (r RulesDAO) Get(ctx context.Context, rURL string) (Rule, bool) {
	u, err := url.Parse(rURL)
	if err != nil {
		log.Printf("[WARN] failed to parse url=%s, error=%v", rURL, err)
		return Rule{}, false
	}

	var rules []Rule
	q := bson.M{fieldDomain: u.Host, fieldEnabled: true}
	log.Printf("[DEBUG] query %v", q)
	cursor, err := r.Find(ctx, q)
	if err != nil {
		log.Printf("[DEBUG] error looking for rules for %s", rURL)
		return Rule{}, false
	}
	if err := cursor.All(ctx, &rules); err != nil || len(rules) == 0 {
		log.Printf("[DEBUG] no custom rule for %s", rURL)
		return Rule{}, false
	}
	for i := range rules {
		if rules[i].MatchesURL(rURL) {
			log.Printf("[INFO] found rule for %s = [%v]", rURL, rules[i])
			return rules[i], true
		}
	}
	log.Printf("[DEBUG] rule for %s doesn't match %s, match_url=%q", u.Host, rURL, rules[0].MatchURLs)
	return Rule{}, false
}

// MatchesURL reports whether the rule applies to rURL. A rule without match URLs applies to every URL of its
// domain; otherwise rURL has to contain one of them. Blank entries are ignored, so a stored [""] matches everything.
func (s Rule) MatchesURL(rURL string) bool {
	restricted := false
	for _, m := range s.MatchURLs {
		if m = strings.TrimSpace(m); m == "" {
			continue
		}
		restricted = true
		if strings.Contains(rURL, m) {
			return true
		}
	}
	return !restricted
}

// GetByID returns record by id
func (r RulesDAO) GetByID(ctx context.Context, id bson.ObjectID) (Rule, bool) {
	var rule Rule
	err := r.Collection.FindOne(ctx, bson.M{fieldID: id}).Decode(&rule)
	return rule, err == nil
}

// Save upsert rule
func (r RulesDAO) Save(ctx context.Context, rule Rule) (Rule, error) {
	rule = withEmptySlices(rule)
	ch, err := r.UpdateOne(ctx, bson.M{fieldDomain: rule.Domain}, bson.M{opSet: rule}, options.UpdateOne().SetUpsert(true))
	if err != nil {
		log.Printf("[WARN] failed to save, error=%v, article=%v", err, rule)
		return rule, err
	}
	if ch.UpsertedID != nil {
		if oid, ok := ch.UpsertedID.(bson.ObjectID); ok {
			rule.ID = oid
		}
	}
	// if rule was updated, we have no id, so try to find it by domain
	if rule.ID == bson.NilObjectID {
		var found Rule
		err = r.Collection.FindOne(ctx, bson.M{fieldDomain: rule.Domain}).Decode(&found)
		if err == nil {
			rule.ID = found.ID
		}
	}
	return rule, err
}

// SaveIfAbsent stores the rule only when the domain has no rule yet, enabled or not, and reports
// whether it did. An existing rule is never touched, unlike Save which replaces it.
func (r RulesDAO) SaveIfAbsent(ctx context.Context, rule Rule) (bool, error) {
	rule = withEmptySlices(rule)
	ch, err := r.UpdateOne(ctx, bson.M{fieldDomain: rule.Domain}, bson.M{opSetOnInsert: rule}, options.UpdateOne().SetUpsert(true))
	if err != nil {
		log.Printf("[WARN] failed to save, error=%v, article=%v", err, rule)
		return false, err
	}
	return ch.UpsertedID != nil, nil
}

// withEmptySlices normalises nil slices to empty ones so cleared multi-value fields are stored as BSON
// arrays ([]) rather than null (the driver encodes nil slices as null), keeping the stored type stable.
func withEmptySlices(rule Rule) Rule {
	if rule.MatchURLs == nil {
		rule.MatchURLs = []string{}
	}
	if rule.Excludes == nil {
		rule.Excludes = []string{}
	}
	if rule.TestURLs == nil {
		rule.TestURLs = []string{}
	}
	return rule
}

// Disable marks enabled=false, by id
func (r RulesDAO) Disable(ctx context.Context, id bson.ObjectID) error {
	_, err := r.UpdateOne(ctx, bson.M{fieldID: id}, bson.M{opSet: bson.M{fieldEnabled: false}})
	return err
}

// All returns list of all rules, both enabled and disabled
func (r RulesDAO) All(ctx context.Context) []Rule {
	cursor, err := r.Find(ctx, bson.M{})
	if err != nil {
		log.Printf("[WARN] failed to retrieve all rules, error=%v", err)
		return []Rule{}
	}
	var result []Rule
	if err = cursor.All(ctx, &result); err != nil {
		log.Printf("[WARN] failed to retrieve all rules, error=%v", err)
		return []Rule{}
	}
	return result
}

func (s Rule) String() string {
	return fmt.Sprintf("{id=%s, domain=%s, content=%s, enabled=%v}", s.ID.Hex(), s.Domain, s.Content, s.Enabled)
}
