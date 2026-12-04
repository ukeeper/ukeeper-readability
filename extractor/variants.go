package extractor

import (
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// A digest item often starts with a linked title in its own div. Readeck removes
// link-dense divs even when the next block is the description of that link.
func keepDigestTitles(doc *goquery.Selection) {
	doc.Find("li > div:first-child, article > div:first-child").Each(func(_ int, title *goquery.Selection) {
		summary := title.Next()
		if !summary.Is("p,div") || title.Closest("nav,header,footer,[role=navigation]").Length() > 0 {
			return
		}
		link := title.Find("a[href]")
		if link.Length() != 1 || strings.TrimSpace(link.Text()) == "" || strings.TrimSpace(title.Text()) != strings.TrimSpace(link.Text()) {
			return
		}
		if hasBlock(title.Nodes[0]) || title.Find("img,svg,button").Length() > 0 || summary.Find("ul,ol").Length() > 0 {
			return
		}
		prose := summary.Clone()
		prose.Find("a,button,script,style").Remove()
		if strings.TrimSpace(prose.Text()) == "" {
			return
		}
		n := title.Nodes[0]
		n.Data, n.DataAtom = "p", atom.P
	})
}

// collapseVariants removes the second copy of each block a page makes twice for different screens or themes, as
// variantPairs finds them, and keeps both when the preferred copy hides some of itself. it is for html that readeck
// does not judge, such as what a rule selects; on the readeck path markVariants
// and resolveVariants keep a copy whatever readeck deletes
func collapseVariants(root *goquery.Selection) {
	for _, pair := range variantPairs(root) {
		if !hidesSome(pair.preferred) {
			pair.alternate.Remove()
		}
	}
}

// hidesSome reports whether s, a wrapper around it or anything in it is not shown until a script shows it, by the
// hidden attribute or an inline style; aria-hidden does not count, as it hides an element from screen readers only,
// such as an icon in a link. a preferred copy that hides some keeps its alternate on paths where readeck does not
// drop hidden elements
func hidesSome(s *goquery.Selection) bool {
	for n := s.Nodes[0]; n != nil; n = n.Parent {
		if n.Type == html.ElementNode && notShown(n) {
			return true
		}
	}
	for _, d := range s.Find("*").EachIter() {
		if notShown(d.Nodes[0]) {
			return true
		}
	}
	return false
}

// notShown reports whether a browser leaves element n out until a script or the reader shows it: it carries the
// hidden attribute or an inline style that hides it, or it is a template, a popover, or a dialog or details element
// that is not open. inert does not count: an inert contents list, as one waiting to fade in, still reads as one
func notShown(n *html.Node) bool {
	if n.DataAtom == atom.Template {
		return true
	}
	open := false
	for _, a := range n.Attr {
		if a.Key == hiddenAttr || a.Key == "popover" || hidingStyle(a) {
			return true
		}
		open = open || a.Key == "open"
	}
	return (n.DataAtom == atom.Dialog || n.DataAtom == atom.Details) && !open
}

// variantPairs lists every pair of copies found on the page: charts and themed pictures, carousel card grids,
// responsive pull quotes, repeated contents lists and neighboring blocks made for two screens. no element is
// in two pairs as the copy to remove
func variantPairs(root *goquery.Selection) []mediaPair {
	var pairs []mediaPair
	var kept, removed []*html.Node
	// blocks come before the pictures they hold: a theme pair inside a grid that goes with its carousel copy is
	// then left out, and does not keep the grid
	for _, pair := range slices.Concat(cardGridPairs(root), quotePanelPairs(root), tocPairs(root), responsiveTwins(root),
		mediaAlternatives(root)) {
		// of two identical copies, keep the one the page shows when the preferred one is hidden, as a contents list
		// repeated in a closed details element for small screens
		if hidesSome(pair.preferred) && !hidesSome(pair.alternate) && printOf(pair.preferred) == printOf(pair.alternate) {
			pair.preferred, pair.alternate = pair.alternate, pair.preferred
		}
		p, a := pair.preferred.Nodes[0], pair.alternate.Nodes[0]
		// a pair may not remove what an earlier pair keeps, nor keep what an earlier pair removes, or the two
		// together could leave no copy at all
		if slices.ContainsFunc(kept, func(k *html.Node) bool { return inside(k, a) }) ||
			slices.ContainsFunc(removed, func(r *html.Node) bool { return inside(p, r) || inside(a, r) }) {
			continue
		}
		kept, removed = append(kept, p), append(removed, a)
		pairs = append(pairs, pair)
	}
	return pairs
}

// inside reports whether n is outer or one of its descendants
func inside(n, outer *html.Node) bool {
	for ; n != nil; n = n.Parent {
		if n == outer {
			return true
		}
	}
	return false
}

// Find adjacent variants while the original CSS classes and wrappers still exist.
type mediaPair struct{ preferred, alternate *goquery.Selection }

func mediaAlternatives(root *goquery.Selection) []mediaPair {
	var pairs []mediaPair
	root.Find("picture[class],img[class],svg[class][aria-label],div.--light,div.--dark").Each(func(_ int, a *goquery.Selection) {
		b := a.Next()
		if b.Length() == 0 || goquery.NodeName(a) != goquery.NodeName(b) {
			return
		}
		for n := a.Nodes[0].NextSibling; n != nil && n != b.Nodes[0]; n = n.NextSibling {
			if n.Type == html.TextNode && strings.TrimSpace(n.Data) != "" {
				return
			}
		}
		var pair mediaPair
		if a.Is("svg") {
			pair = chartPair(a, b)
		} else {
			pair = themePair(a, b)
		}
		if pair.preferred != nil {
			pairs = append(pairs, pair)
		}
	})
	return pairs
}

// tagSVG is the name of the svg element
const tagSVG = "svg"

// variantAttribute marks the copies of a pair while readeck judges the page: the preferred copy carries the pair's
// number and the other copy the number with a minus sign
const variantAttribute = "data-ukeeper-variant"

// variantPrint is what resolveVariants compares the preferred copy against once readeck has judged it: its text
// with whitespace collapsed, and how many links and pictures it holds
type variantPrint struct {
	text          string
	links, medias int
}

// holds reports whether a copy with print p holds all of a copy with print o: its text, and at least as many links
// and pictures, as a carousel holds its grid's cards besides its own slide counter
func (p variantPrint) holds(o variantPrint) bool {
	return strings.Contains(p.text, o.text) && p.links >= o.links && p.medias >= o.medias
}

func printOf(s *goquery.Selection) variantPrint {
	return variantPrint{text: strings.Join(strings.Fields(s.Text()), " "), links: s.Find("a[href]").Length(),
		medias: s.Find("img,video,audio,iframe,embed,object,svg").AddSelection(s.Filter("img,video,audio,iframe,svg")).Length()}
}

// markVariants marks the pairs variantPairs finds, so that readeck judges both copies, and returns what each
// preferred copy holds, by pair number. a page that already carries the attribute is left alone
func markVariants(root *goquery.Selection) map[string]variantPrint {
	if root.Find("["+variantAttribute+"]").Length() > 0 {
		return nil
	}
	prints := map[string]variantPrint{}
	marked := map[*html.Node]bool{}
	for _, pair := range variantPairs(root) {
		// readeck keeps a template or a popover, so a preferred copy in or holding one could replace the copy shown
		if marked[pair.alternate.Nodes[0]] || hidesSome(pair.preferred) {
			continue
		}
		id, seen := pair.preferred.Attr(variantAttribute)
		if marked[pair.preferred.Nodes[0]] && (!seen || strings.HasPrefix(id, "-")) {
			continue
		}
		if !seen {
			id = strconv.Itoa(len(prints) + 1)
			pair.preferred.SetAttr(variantAttribute, id)
			prints[id] = printOf(pair.preferred)
			marked[pair.preferred.Nodes[0]] = true
		}
		pair.alternate.SetAttr(variantAttribute, "-"+id)
		marked[pair.alternate.Nodes[0]] = true
	}
	return prints
}

// resolveVariants removes each copy marked as the alternate when readeck kept its preferred copy with everything it
// held, or still holds all the other copy holds, and takes the marks off. when readeck dropped the preferred copy, or part of
// it that the other copy still holds, the other copy stays, so the article keeps what the page shows
func resolveVariants(root *goquery.Selection, prints map[string]variantPrint) {
	marked := root.Find("[" + variantAttribute + "]")
	kept := map[string]variantPrint{} // what each preferred copy readeck kept holds now
	intact := map[string]bool{}
	for _, s := range marked.EachIter() {
		id := s.AttrOr(variantAttribute, "")
		if p, ok := prints[id]; ok {
			now := printOf(s)
			kept[id], intact[id] = now, now == p
		}
	}
	for _, s := range marked.EachIter() {
		id := s.AttrOr(variantAttribute, "")
		s.RemoveAttr(variantAttribute)
		other, ok := strings.CutPrefix(id, "-")
		if !ok {
			continue
		}
		// the copy goes when its preferred copy kept everything it held, or still holds everything this copy holds
		// now, as when readeck dropped the videos of the cards from both
		if now, seen := kept[other]; seen && (intact[other] || now.holds(printOf(s))) {
			s.Remove()
		}
	}
}

// tocPairs pairs labeled contents lists in one article that point at the same sections in the same order. the
// copy kept is the one with a note of its own, else the later one; a list inside another is not paired with it
func tocPairs(root *goquery.Selection) []mediaPair {
	var pairs []mediaPair
	root.Find("article").AddBackFiltered("article").Each(func(_ int, article *goquery.Selection) {
		var previous []toc
		article.Find("nav[aria-label]").Each(func(_ int, nav *goquery.Selection) {
			if nav.Closest("article").Get(0) != article.Get(0) {
				return
			}
			item := readTOC(nav)
			if len(item.links) < 2 {
				return
			}
			for i, old := range previous {
				if item.label != old.label || !slices.Equal(item.links, old.links) ||
					old.node.Contains(nav.Nodes[0]) || nav.Contains(old.node.Nodes[0]) {
					continue
				}
				if old.removable && item.extra == "" {
					pairs = append(pairs, mediaPair{preferred: nav, alternate: old.node})
					previous[i] = item
					return
				}
				if item.removable {
					pairs = append(pairs, mediaPair{preferred: old.node, alternate: nav})
					return
				}
			}
			previous = append(previous, item)
		})
	})
	return pairs
}

func chartPair(a, b *goquery.Selection) mediaPair {
	label := a.AttrOr("aria-label", "")
	if label == "" || label != b.AttrOr("aria-label", "") || strings.TrimSpace(a.Text()) != strings.TrimSpace(b.Text()) ||
		!slices.Equal(linkTargets(a), linkTargets(b)) {
		return mediaPair{}
	}
	for _, class := range strings.Fields(a.AttrOr("class", "")) {
		if prefix, ok := variantPrefix(class, "wide"); ok && b.HasClass(prefix+"narrow") {
			return mediaPair{b, a}
		}
		if prefix, ok := variantPrefix(class, "narrow"); ok && b.HasClass(prefix+"wide") {
			return mediaPair{a, b}
		}
	}
	return mediaPair{}
}

func themePair(light, dark *goquery.Selection) mediaPair {
	if dark.Is(".light-mode,.--light") {
		light, dark = dark, light
	}
	modes := light.HasClass("light-mode") && dark.Is(".dark-mode,.dark-mode-alternative") ||
		light.HasClass("--light") && dark.HasClass("--dark")
	if !modes {
		return mediaPair{}
	}
	if light.Is("div") {
		if light.Children().Length() != 1 || dark.Children().Length() != 1 || strings.TrimSpace(light.Text()+dark.Text()) != "" {
			return mediaPair{}
		}
		light, dark = light.ChildrenFiltered("img"), dark.ChildrenFiltered("img")
	}
	img := func(s *goquery.Selection) *goquery.Selection { return s.Find("img").AddSelection(s.Filter("img")) }
	l, d := img(light), img(dark)
	if l.Length() != 1 || d.Length() != 1 || strings.TrimSpace(l.AttrOr("src", "")+l.AttrOr("srcset", "")) == "" || l.AttrOr("alt", "") != d.AttrOr("alt", "") {
		return mediaPair{}
	}
	return mediaPair{light, dark}
}

func variantPrefix(class, mode string) (string, bool) {
	if class == mode {
		return "", true
	}
	if strings.HasSuffix(class, "-"+mode) {
		return strings.TrimSuffix(class, mode), true
	}
	return "", false
}

type toc struct {
	node         *goquery.Selection
	label, extra string
	links        [][2]string
	removable    bool
}

// Two labeled navigation blocks must point at the same sections in the same
// order. Keep any note or illustration that belongs to only one of the blocks.
func readTOC(nav *goquery.Selection) toc {
	item := toc{node: nav, label: nav.AttrOr("aria-label", "")}
	if strings.TrimSpace(item.label) == "" {
		return item
	}
	for _, a := range nav.Find("a").EachIter() {
		href := a.AttrOr("href", "")
		if !strings.HasPrefix(href, "#") || href == "#" {
			item.links = nil
			return item
		}
		item.links = append(item.links, [2]string{href, strings.Join(strings.Fields(a.Text()), " ")})
	}
	rest := nav.Clone()
	rest.Find("a").Remove()
	item.extra = strings.Join(strings.Fields(rest.Text()), " ")
	item.removable = item.extra == ""
	for _, link := range item.links {
		if item.extra == link[1] {
			item.removable = true
		}
	}
	if nav.Find("img,picture,video,audio,iframe,svg[role=img],svg[aria-label],input").Length() > 0 {
		item.removable = false
	}
	return item
}

// cardGridPairs pairs a small-screen carousel with the neighboring grid that repeats its cards: the grid's articles
// must be identical and it must hold nothing else. the carousel is preferred; when readeck drops a hidden slide,
// resolveVariants keeps the grid
func cardGridPairs(root *goquery.Selection) []mediaPair {
	var pairs []mediaPair
	for _, carousel := range root.Find("[aria-roledescription=carousel]").EachIter() {
		grid := carousel.Next()
		cards := carousel.Find("article")
		others := grid.Find("article")
		if cards.Length() == 0 || cards.Length() != others.Length() {
			continue
		}
		if grid.Is("a,button,input,img,svg,video,audio,iframe,canvas,object,embed") {
			continue
		}
		rest := grid.Clone()
		rest.Find("article").Remove()
		if strings.TrimSpace(rest.Text()) != "" || rest.Find("a,img,svg,input,video,audio,iframe,canvas,button,object,embed").Length() > 0 {
			continue
		}
		equal := true
		for i, card := range cards.EachIter() {
			a, err := goquery.OuterHtml(card)
			b, berr := goquery.OuterHtml(others.Eq(i))
			if err != nil || berr != nil || a != b {
				equal = false
				break
			}
		}
		if equal {
			pairs = append(pairs, mediaPair{preferred: carousel, alternate: grid})
		}
	}
	return pairs
}

// Keep the small-screen rendering of an explicitly responsive pull quote. The
// two panels must have identical prose and picture descriptions, with no links
// or other interactive content that could belong to only one layout.
func quotePanelPairs(root *goquery.Selection) []mediaPair {
	var pairs []mediaPair
	for _, wide := range root.Find("div.hidden").EachIter() {
		narrow := wide.Prev()
		if narrow.Length() == 0 || narrow.HasClass("hidden") {
			continue
		}
		matched := false
		for _, class := range strings.Fields(wide.AttrOr("class", "")) {
			if prefix, ok := strings.CutSuffix(class, ":block"); ok && narrow.HasClass(prefix+":hidden") {
				matched = true
				break
			}
		}
		if !matched || strings.TrimSpace(narrow.Text()) == "" || narrow.Text() != wide.Text() {
			continue
		}
		both := narrow.AddSelection(wide)
		if both.Find("a,button,input,svg,video,audio,iframe,canvas,table,ul,ol").Length() > 0 {
			continue
		}
		a, b := wide.Find("img"), narrow.Find("img")
		if a.Length() == 1 && b.Length() == 1 && a.AttrOr("alt", "") == b.AttrOr("alt", "") && wide.Find("p").Length() == 1 && narrow.Find("p").Length() == 1 {
			pairs = append(pairs, mediaPair{preferred: narrow, alternate: wide})
		}
	}
	return pairs
}

// Remove the short prompt surrounding a standalone subscription form. Readeck
// removes the form itself, leaving a heading and instructions for a missing input.
func removeSubscriptionPrompts(root *goquery.Selection) {
	for _, form := range root.Find("form").EachIter() {
		if !strings.Contains(strings.ToLower(form.AttrOr("id", "")+" "+form.AttrOr("class", "")), "subscr") {
			continue
		}
		box := form.Parent()
		children := box.Children()
		if !box.Is("div,aside") || children.Length() != 3 || !children.First().Is("h2,h3,h4,h5,h6") ||
			children.Eq(1).Get(0) != form.Get(0) || !children.Last().Is("p") {
			continue
		}
		if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(children.First().Text())), "subscribe") ||
			form.Find("input[type=email],input[name=email]").Length() == 0 {
			continue
		}
		if box.Find("a,img,svg,picture,video,audio,iframe").Length() == 0 && len(strings.Fields(children.Last().Text())) <= 30 {
			box.Remove()
		}
	}
}

// responsiveTwins finds neighboring elements that are one block made twice for different screens, such as
// Meduza's related-article card with a desktop and a mobile class: the same tag, the same text, the same link and
// media addresses, and classes that differ by a name for a screen size, as desktop, mobile, wide, narrow or md:hidden.
// the first is preferred, and a third copy pairs with the first too. table cells and rows are never twins, as a
// cell removed would shift the rest of its row under the wrong heading. a block repeated with the same class, or with
// classes that differ otherwise, is the page's own repetition and stays; code is compared with its indentation; and
// charts drawn twice are left to mediaAlternatives, which keeps the narrow one
func responsiveTwins(root *goquery.Selection) []mediaPair {
	var pairs []mediaPair
	first := map[*html.Node]*goquery.Selection{}
twins:
	for _, s := range root.Find("[class]").EachIter() {
		next := s.Next()
		if next.Length() == 0 || goquery.NodeName(next) != goquery.NodeName(s) || s.Is("svg,td,th,tr,col,thead,tbody,tfoot,[role=cell],[role=gridcell],[role=row],[role=columnheader],[role=rowheader]") ||
			!screenClasses(s.AttrOr("class", ""), next.AttrOr("class", "")) {
			continue
		}
		for n := s.Nodes[0].NextSibling; n != nil && n != next.Nodes[0]; n = n.NextSibling {
			if n.Type != html.TextNode || strings.TrimSpace(n.Data) != "" {
				continue twins
			}
		}
		if len(strings.Fields(s.Text())) < 3 || twinText(s) != twinText(next) || !slices.Equal(twinTargets(s), twinTargets(next)) {
			continue
		}
		preferred := s
		if f, ok := first[s.Nodes[0]]; ok {
			preferred = f
		}
		first[next.Nodes[0]] = preferred
		pairs = append(pairs, mediaPair{preferred: preferred, alternate: next})
	}
	return pairs
}

// reScreenClass matches a class name that says which screen a block is for: one with a part naming a device, as
// card--desktop or mobile-container, a Tailwind breakpoint variant of a display utility, as md:hidden or
// max-lg:block, or a Bootstrap display class for a breakpoint, as d-md-none or hidden-xs. size, spacing and
// typography utilities, as text-lg or md:mb-6, do not count
var reScreenClass = regexp.MustCompile(`(?i)(^|[-_])(desktop|mobile|tablet|phone|handset)([-_]|$)|` +
	`^([a-z0-9-]+:)*(max-)?(2xl|xl|lg|md|sm):(hidden|block|flex|inline|inline-block|inline-flex|grid|inline-grid|table|contents)$|` +
	`^d-(xs|sm|md|lg|xl|xxl)-|^(visible|hidden)-(xs|sm|md|lg|xl)`)

// screenClasses reports whether two class attributes differ by a name for a screen size
func screenClasses(a, b string) bool {
	as, bs := strings.Fields(a), strings.Fields(b)
	for _, list := range [][2][]string{{as, bs}, {bs, as}} {
		for _, name := range list[0] {
			if !slices.Contains(list[1], name) && reScreenClass.MatchString(name) {
				return true
			}
		}
	}
	return false
}

// twinText is the text twins must share: with whitespace collapsed, or as it is when the block holds code, where
// indentation is part of the program
func twinText(s *goquery.Selection) string {
	if s.Is("pre,code") || s.Find("pre,code").Length() > 0 {
		return s.Text()
	}
	return strings.Join(strings.Fields(s.Text()), " ")
}

// twinTargets lists the link and media addresses in s, lazy and srcset ones included, in order
func twinTargets(s *goquery.Selection) []string {
	var out []string
	for _, e := range s.Find("*").AddSelection(s).EachIter() {
		if goquery.NodeName(e) == tagSVG {
			drawing, _ := goquery.OuterHtml(e)
			out = append(out, "svg="+drawing)
		}
		for _, a := range e.Nodes[0].Attr {
			if addressAttrs[a.Key] || a.Key == "srcdoc" {
				out = append(out, a.Key+"="+a.Val)
			}
		}
	}
	return out
}

// linkTargets lists the addresses elements in s point at with href, links and the pictures an svg draws included,
// in order
func linkTargets(s *goquery.Selection) []string {
	var out []string
	for _, e := range s.Find("*").AddSelection(s).EachIter() {
		for _, a := range e.Nodes[0].Attr {
			if a.Key == attrHref {
				out = append(out, a.Val)
			}
		}
	}
	return out
}

// addressAttrs are the attributes that name a link or a media file: those of sourceAttrs, lazy and srcset ones
// included, and the others an element can name an address with
var addressAttrs = func() map[string]bool {
	m := map[string]bool{}
	for _, name := range slices.Concat(sourceAttrs, []string{attrHref, "data-lazy-src", "data-original", attrPoster, "data"}) {
		m[name] = true
	}
	return m
}()
