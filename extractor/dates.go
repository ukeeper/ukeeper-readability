package extractor

import (
	"cmp"
	"encoding/json"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// names of the meta tags that say when a page was published and last modified, in the order they are read
var (
	publishedMeta = []string{metaPublished, "parsely-pub-date", "citation_publication_date", "citation_date",
		"dc.date.issued", "dcterms.issued"}
	modifiedMeta = []string{"article:modified_time", "og:updated_time", "dcterms.modified"}
)

// metaPublished is the meta tag most sites say their publication time in; the page a site's code makes carries it too
const metaPublished = "article:published_time"

const (
	attrProperty = "property"
	attrTypeof   = "typeof"
)

// elements a page marks as dates, by microdata, RDFa, microformats or the class names of WordPress themes; ownDates
// takes only those of the page's article. the class names say little: a theme that shows only the day of an update
// may give it the classes of the publication, and one that shows only the publication the class of an update
const (
	publishedMarks = publishedProps + `, meta[name="datePublished"], .dt-published, time.published, ` +
		`time.entry-date:not(.updated):not(.updated-date)`
	modifiedMarks = `[itemprop~="dateModified"], [property="dateModified"], meta[name="dateModified"], .dt-updated`
	// updatedMark is read only beside a date of publication
	updatedMark = `, time.updated:not(.entry-date):not(.published)`

	// notPublished are no publication whatever else marks them: the modification, and the meta tag in which the theme
	// Virtue gives the day of the last edit as datePublished
	notPublished = `[itemprop~="dateModified"]:not([itemprop~="datePublished"]), [property="dateModified"], .postdate > meta`
	// publishedProps are no modification either
	publishedProps = `[itemprop~="datePublished"], [property="datePublished"], time[pubdate]`
)

// pageDates returns when the page says its article was published and last modified, each with the offset the page
// gives, and zero for one it does not state. a wrong date is worse than none, so a source that states several days
// is passed over, as on a list of articles, and so is a date that cannot be right: one in the future, or a
// modification before the publication. the time a server gives in Last-Modified is never read, as it is often the
// time of a deployment
func pageDates(doc *goquery.Document, pageURL *url.URL, now time.Time) (published, modified time.Time) {
	cutLongWords(doc)
	ld := readJSONLD(doc)
	marked, updatedMarks := ownDates(doc, publishedMarks, notPublished), modifiedMarks
	if len(marked) > 0 {
		updatedMarks += updatedMark
	}
	sources := [][]string{metaDates(doc, publishedMeta), ld.published, marked}
	if !ld.event && !marksEvent(doc) {
		sources = append(sources, addressDate(pageURL))
	}
	published = firstDate(now, sources...)
	modified = firstDate(now, metaDates(doc, modifiedMeta), ld.modified, ownDates(doc, updatedMarks, publishedProps))
	return withoutBuildTimes(doc, pageURL, published, modified)
}

// withoutBuildTimes leaves out the dates that say when the site was built, as static site generators give them in
// their meta tags, and those that contradict each other
func withoutBuildTimes(doc *goquery.Document, pageURL *url.URL, published, modified time.Time) (pub, mod time.Time) {
	// a post has its day in the address or from the name of its file, without a time
	mayBeBuild := !published.IsZero() && !isMidnight(published) && len(addressDate(pageURL)) == 0
	// Hexo takes the modification from the file, which a build from a repository has just written, and for a page
	// without a date the publication too. such a time has milliseconds, as few dates an author gave have, and no
	// modification after it
	if doc.Find(`meta[name="generator"][content^="Hexo"]`).Length() > 0 {
		if mayBeBuild && published.Nanosecond() != 0 && modified.Sub(published) < time.Minute {
			published = time.Time{}
		}
		modified = time.Time{}
	}
	// Jekyll gives a page without a date the time of the build. one the page shows is taken as its own
	if mayBeBuild && doc.Find(`meta[name="generator"][content^="Jekyll"]`).Length() > 0 && !showsTime(doc, published) {
		if modified.Equal(published) {
			modified = time.Time{}
		}
		published = time.Time{}
	}

	// a post scheduled ahead is modified shortly before its publication, so only the modification is in doubt
	const scheduled = 30 * 24 * time.Hour
	switch {
	case modified.IsZero() || !modified.Before(published):
		return published, modified
	case published.Sub(modified) > scheduled:
		return time.Time{}, time.Time{}
	}
	return published, time.Time{}
}

func isMidnight(t time.Time) bool {
	return t.Hour() == 0 && t.Minute() == 0 && t.Second() == 0
}

// showsTime reports whether the page shows this very time, in a time element or as the theme Chirpy does, with the
// Unix time in data-ts. one in the footer of the site may hold the time of the build for the year of the copyright
func showsTime(doc *goquery.Document, at time.Time) bool {
	unix := strconv.FormatInt(at.Unix(), 10)
	return slices.ContainsFunc(doc.Find("time[datetime], [data-ts]").Nodes, func(n *html.Node) bool {
		t, ok := parseDate(nodeAttr(n, "datetime"), at)
		return (ok && t.Equal(at) || nodeAttr(n, "data-ts") == unix) && !inSiteFooter(n)
	})
}

func inSiteFooter(n *html.Node) bool {
	inFooter := false
	for p := range n.Ancestors() {
		if p.DataAtom == atom.Article {
			return false
		}
		inFooter = inFooter || p.DataAtom == atom.Footer
	}
	return inFooter
}

// cutLongWords shortens the attributes the dates are found by. the parser repeats an unclosed tag with all its
// attributes in every paragraph after it, so that reading a long one each time would take minutes on a small page.
// WordPress puts the word that marks an article before a class for each of its tags, so the start is enough
func cutLongWords(doc *goquery.Document) {
	const maxWords = 300
	names := []string{attrClass, "itemprop", attrProperty, "itemtype", attrTypeof}
	for _, root := range doc.Nodes {
		for n := range root.Descendants() {
			for i, a := range n.Attr {
				if len(a.Val) > maxWords && slices.Contains(names, a.Key) {
					n.Attr[i].Val = a.Val[:max(0, strings.LastIndexByte(a.Val[:maxWords], ' '))]
				}
			}
		}
	}
}

func firstDate(now time.Time, sources ...[]string) time.Time {
	for _, values := range sources {
		if t, ok := oneDate(values, now); ok {
			return t
		}
	}
	return time.Time{}
}

// oneDate is the first of the values when all those that are dates name one day
func oneDate(values []string, now time.Time) (time.Time, bool) {
	var res time.Time
	for _, v := range values {
		t, ok := parseDate(v, now)
		if !ok {
			continue
		}
		if !res.IsZero() && t.Format(time.DateOnly) != res.Format(time.DateOnly) {
			return time.Time{}, false
		}
		if res.IsZero() {
			res = t
		}
	}
	return res, !res.IsZero()
}

// metaDates are the contents of the first of the named meta tags the page has
func metaDates(doc *goquery.Document, names []string) []string {
	for _, name := range names {
		var res []string
		doc.Find("meta[content]").Each(func(_ int, m *goquery.Selection) {
			for _, attr := range []string{attrProperty, "name"} {
				if strings.EqualFold(m.AttrOr(attr, ""), name) {
					res = append(res, m.AttrOr("content", ""))
					return
				}
			}
		})
		if len(res) > 0 {
			return res
		}
	}
	return nil
}

// ownDates are the dates of the elements the selector matches that belong to the page's article: they lie in it or are
// of an item around it, and in no comment, aside, other article or other item, as a book the article is about. what
// the except selector matches is left out with all in it
func ownDates(doc *goquery.Document, selector, except string) []string {
	marks := map[*html.Node]bool{}
	for _, n := range doc.Find(selector).Nodes {
		marks[n] = true
	}
	if len(marks) == 0 {
		return nil
	}
	around := aroundArticle(doc)
	if len(around) == 0 {
		return nil
	}
	skipped := map[*html.Node]bool{}
	for _, n := range doc.Find(except).Nodes {
		skipped[n] = true
	}
	hasEntry := slices.ContainsFunc(slices.Collect(maps.Keys(around)), isEntry)

	var res []string
	// inside is whether n is in the article element, own whether the item it is in is the page's own
	var walk func(n *html.Node, inside, own bool)
	walk = func(n *html.Node, inside, own bool) {
		if skipped[n] || !around[n] && (isRemark(n) || isEntry(n) || isItem(n)) {
			return
		}
		inside = inside || isEntry(n)
		if isItem(n) {
			own = isOwnType(n)
		}
		if marks[n] {
			// a class name says what a date is only in an article element, a property says it of the item
			isMeta, isProperty := n.DataAtom == atom.Meta, nodeAttr(n, "itemprop") != "" || nodeAttr(n, attrProperty) != ""
			if own && (isMeta || isProperty && !hasEntry) || inside && (own || !isProperty) {
				res = append(res, markedDate(n))
			}
		}
		for c := range n.ChildNodes() {
			walk(c, inside, own)
		}
	}
	for _, n := range doc.Nodes {
		walk(n, false, true)
	}
	return res
}

// aroundArticle are the title of the page's article and the elements around it. the title is the h1 of the first
// article element, or that element itself when the page marks it as its main one, or else the only h1 of the page.
// it is empty when the page does not tell which article is its own: when several have a title, as on a list, or when
// the one that has it comes after another
func aroundArticle(doc *goquery.Document) map[*html.Node]bool {
	var first *html.Node                  // first article element of the page
	titles := map[*html.Node]*html.Node{} // article element to its title
	var outside []*html.Node              // h1 in no article element
	var walk func(n, entry *html.Node)
	walk = func(n, entry *html.Node) {
		outermost := entry == nil && isEntry(n)
		if isRemark(n) && !outermost {
			return
		}
		if outermost && first == nil {
			first = n
		}
		if isEntry(n) {
			entry = n
			if hasWord(n, "itemprop", "blogPost", "mainEntity") {
				titles[n] = n
			}
		}
		if n.DataAtom == atom.H1 {
			if entry == nil {
				outside = append(outside, n)
			} else if titles[entry] == nil {
				titles[entry] = n
			}
		}
		for c := range n.ChildNodes() {
			walk(c, entry)
		}
	}
	for _, n := range doc.Nodes {
		walk(n, nil)
	}

	var title *html.Node
	switch {
	case len(titles) == 1:
		title = slices.Collect(maps.Values(titles))[0]
	case len(titles) == 0 && len(outside) == 1:
		title, first = outside[0], nil
	default:
		return nil
	}
	res := map[*html.Node]bool{title: true}
	for n := range title.Ancestors() {
		res[n] = true
	}
	if first != nil && !res[first] {
		return nil
	}
	return res
}

func isEntry(n *html.Node) bool {
	return n.DataAtom == atom.Article || hasWord(n, "class", "h-entry", "hentry")
}

// isItem reports whether the element holds an item of its own, in microdata or RDFa
func isItem(n *html.Node) bool {
	return slices.ContainsFunc(n.Attr, func(a html.Attribute) bool { return a.Key == "itemscope" || a.Key == attrTypeof })
}

// types of schema.org beside those that end in Article or Event
var (
	articleTypes = []string{"BlogPosting", "LiveBlogPosting", "SocialMediaPosting", "DiscussionForumPosting", "Report"}
	// pageTypes are types whose datePublished is the day the page was published. that of another, as a Book or a Movie,
	// may be the day of the thing the page is about
	pageTypes  = []string{"CreativeWork", "WebPage", "Blog", "Review"}
	eventTypes = []string{"EventSeries", "Festival", "Hackathon", "CourseInstance"}
)

func isArticleType(name string) bool {
	return strings.HasSuffix(name, "Article") || slices.Contains(articleTypes, name)
}

func isEventType(name string) bool {
	return strings.HasSuffix(name, "Event") || slices.Contains(eventTypes, name)
}

// typeName is the name of a type written with its vocabulary, as https://schema.org/Article or schema:Article
func typeName(s string) string { return s[strings.LastIndexAny(s, "/#:")+1:] }

// itemTypes are the names of the types an element has in microdata and RDFa
func itemTypes(n *html.Node) []string {
	types := append(strings.Fields(nodeAttr(n, "itemtype")), strings.Fields(nodeAttr(n, attrTypeof))...)
	for i, t := range types {
		types[i] = typeName(t)
	}
	return types
}

// isOwnType reports whether the item may be the page or its article: by its type, or because it has none
func isOwnType(item *html.Node) bool {
	types := itemTypes(item)
	return len(types) == 0 || slices.ContainsFunc(types, func(name string) bool {
		return isArticleType(name) || slices.Contains(pageTypes, name)
	})
}

// isRemark reports whether the element holds a comment, a review or matter beside the article
func isRemark(n *html.Node) bool {
	return n.DataAtom == atom.Aside || hasWord(n, "class", "comment", "p-comment", "h-cite") ||
		hasWord(n, "itemprop", "comment", "review") || hasWord(n, "property", "comment", "review")
}

func hasWord(n *html.Node, attr string, words ...string) bool {
	for word := range strings.FieldsSeq(nodeAttr(n, attr)) {
		if slices.Contains(words, word) {
			return true
		}
	}
	return false
}

func nodeAttr(n *html.Node, name string) string {
	for _, a := range n.Attr {
		if a.Key == name {
			return a.Val
		}
	}
	return ""
}

// markedDate is the date of a marked element: the machine-readable one, else its text. an element with more in it
// than a date is read no further, so that marks around a whole page cost nothing
func markedDate(n *html.Node) string {
	if v := cmp.Or(nodeAttr(n, "datetime"), nodeAttr(n, "content")); v != "" {
		return v
	}
	const maxNodes, maxText = 20, 200
	text, nodes := "", 0
	for d := range n.Descendants() {
		nodes++
		if d.Type == html.TextNode {
			text += d.Data[:min(len(d.Data), maxText+1)]
		}
		if nodes > maxNodes || len(text) > maxText {
			return ""
		}
	}
	return text
}

// jsonLD is what a page says in JSON-LD: the dates of its articles, and whether it is about an event
type jsonLD struct {
	published, modified []string
	event               bool
}

// readJSONLD reads the objects the page describes itself with in JSON-LD
func readJSONLD(doc *goquery.Document) (res jsonLD) {
	const maxScript = 1 << 20
	doc.Find(`script[type="application/ld+json"]`).Each(func(_ int, s *goquery.Selection) {
		// scripts nest in svg and math only, where each would be read with the text of all those in it
		if s.Nodes[0].Namespace != "" {
			return
		}
		text := s.Text()
		var data any
		if len(text) > maxScript || json.Unmarshal([]byte(text), &data) != nil {
			return
		}
		for _, item := range listOf(data) {
			if obj, ok := item.(map[string]any); ok && obj["@graph"] != nil {
				item = obj["@graph"]
			}
			for _, node := range listOf(item) {
				if obj, ok := node.(map[string]any); ok {
					res.add(obj)
				}
			}
		}
	})
	return res
}

// add takes what an object of the page says: the one of a script, or one of its list or its @graph. an object deeper
// in, as in a list of related articles, is not the page's own, and only tells of an event as its main entity
func (ld *jsonLD) add(obj map[string]any) {
	if hasType(obj["@type"], isArticleType) {
		if v, ok := obj["datePublished"].(string); ok {
			ld.published = append(ld.published, v)
		}
		if v, ok := obj["dateModified"].(string); ok {
			ld.modified = append(ld.modified, v)
		}
	}
	for _, v := range []any{obj, obj["mainEntity"]} {
		if o, ok := v.(map[string]any); ok && (o["startDate"] != nil || hasType(o["@type"], isEventType)) {
			ld.event = true
		}
	}
}

// listOf is a JSON-LD value as a list, since it writes a list of one as the value alone
func listOf(v any) []any {
	if list, ok := v.([]any); ok {
		return list
	}
	return []any{v}
}

// hasType reports whether a JSON-LD @type, one name or a list of them, has a name of the kind
func hasType(types any, kind func(name string) bool) bool {
	return slices.ContainsFunc(listOf(types), func(t any) bool {
		name, ok := t.(string)
		return ok && kind(typeName(name))
	})
}

// marksEvent reports whether the page marks an event, whose own day its address may have
func marksEvent(doc *goquery.Document) bool {
	return doc.Find(".h-event").Length() > 0 || slices.ContainsFunc(doc.Find("[itemtype], [typeof]").Nodes, func(n *html.Node) bool {
		return slices.ContainsFunc(itemTypes(n), isEventType)
	})
}

// reAddressDate matches a day in the path of an address, as /2019/11/05/ or /2019-11-05-title
var reAddressDate = regexp.MustCompile(`/((?:19|20)\d\d)(?:/(\d{1,2})/(\d{1,2})(?:/|$)|-(\d\d)-(\d\d)(?:[-/_.]|$))`)

// names in a path of what has a day of its own, which is not the day its page was published
const datedNames = `(?:events?|calendar|meetings?|meetups?|schedules?|agendas?|webinars?|concerts?|conferences?|talks?|incidents?)`

var (
	reDatedSegment = regexp.MustCompile(`(?i)/` + datedNames + `/`)
	// before the day such a name counts as a part of a segment too, as in /upcoming-events/2026-05-14; after it, it may
	// be a word of the title
	reDatedPrefix = regexp.MustCompile(`(?i)[/_-]` + datedNames + `(?:[/_-]|$)`)
)

// addressDate is the day in the page's address, where many blogs and newspapers put the day of publication
func addressDate(pageURL *url.URL) []string {
	loc := reAddressDate.FindStringIndex(pageURL.Path)
	if loc == nil || reDatedSegment.MatchString(pageURL.Path) || reDatedPrefix.MatchString(pageURL.Path[:loc[0]]) {
		return nil
	}
	m := reAddressDate.FindStringSubmatch(pageURL.Path)
	pad := func(s string) string { return strings.Repeat("0", 2-len(s)) + s }
	if m[2] != "" {
		return []string{m[1] + "-" + pad(m[2]) + "-" + pad(m[3])}
	}
	return []string{m[1] + "-" + m[4] + "-" + m[5]}
}

// reISODay matches the day a date starts with, as 2024-07-29 or 2024/07/29
var reISODay = regexp.MustCompile(`^(\d{4})[-/](\d\d)[-/](\d\d)(?:\D|$)`)

// layouts of dates: those with a time and an offset from UTC, and those of a day that name the month. a date in
// digits in another order than ISO, as 03/04/2024, is not read, since it names two days
var (
	timeLayouts = []string{time.RFC3339, "2006-01-02T15:04:05Z0700", "2006-01-02T15:04Z07:00", "2006-01-02 15:04:05Z07:00",
		"2006-01-02 15:04:05 Z0700", time.RFC1123Z, "Mon, 02 Jan 2006 15:04:05 GMT", "Mon, 02 Jan 2006 15:04:05 UTC"}
	// a zone by its letters, as in RFC1123, says no offset, so only the day of such a date is taken
	dayLayouts = []string{time.DateOnly, "January 2, 2006", "Jan 2, 2006", "2 January 2006", "2 Jan 2006",
		"Monday, January 2, 2006", time.RFC1123}
)

const (
	// clockSkew is how far ahead of this server the time of a page may be
	clockSkew = 5 * time.Minute
	// maxRaw is the length of the longest value looked at, a date with space around it
	maxRaw = 300
	// maxOffset is the largest offset from UTC there is, so a day may begin that much before it does in UTC
	maxOffset = 14 * time.Hour
	// firstYear is the earliest year taken for a publication; an earlier one is a placeholder, as year 1
	firstYear = 1800
	maxDate   = 64
)

// parseDate reads a date as pages state them. a day without a time, or with a time in a form not known, is midnight
// UTC of that day. ok is false for what is no date, and for one that cannot be right: in the future, before
// firstYear, or the start of the Unix epoch, which stands for a date not set
func parseDate(s string, now time.Time) (t time.Time, ok bool) {
	if len(s) > maxRaw {
		return time.Time{}, false
	}
	s = strings.TrimSpace(s)
	if len(s) > maxDate {
		return time.Time{}, false
	}
	t, latest := parseLayouts(s, timeLayouts), now.Add(clockSkew)
	if _, offset := t.Zone(); t.IsZero() || time.Duration(offset)*time.Second > maxOffset || time.Duration(-offset)*time.Second > maxOffset {
		if day := reISODay.FindStringSubmatch(s); day != nil {
			s = strings.Join(day[1:], "-")
		}
		year, month, day := parseLayouts(s, dayLayouts).Date()
		t, latest = time.Date(year, month, day, 0, 0, 0, 0, time.UTC), now.Add(maxOffset)
	}
	// the start of the epoch is the evening before in the Americas
	unset := t.Format(time.DateOnly) == "1970-01-01" || t.Format(time.DateOnly) == "1969-12-31"
	if unset || t.Year() < firstYear || t.After(latest) {
		return time.Time{}, false
	}
	return t, true
}

func parseLayouts(s string, layouts []string) time.Time {
	for _, layout := range layouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t
		}
	}
	return time.Time{}
}
