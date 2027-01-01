package hub

import (
	"cmp"
	"html"
	"maps"
	"math"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

type cssDeclaration struct {
	property, value string
	important       bool
}

type cssRule struct {
	selectors    []string
	declarations []cssDeclaration
	author       bool
}

type htmlNode struct {
	tag      string
	attrs    map[string]string
	parent   *htmlNode
	children []*htmlNode
	texts    []string
}

type computedStyle struct {
	props    map[string]string
	custom   map[string]string
	fontSize float64
}

type pageLayout struct {
	rules  []cssRule
	styles map[*htmlNode]*computedStyle
}

type cascadeEntry struct {
	important, author bool
	specificity       [3]int
	order             int
	property, value   string
}

var (
	mediaBound   = regexp.MustCompile(`^\(\s*(max-width|min-width)\s*:\s*([\d.]+)px\s*\)$`)
	mediaCompare = regexp.MustCompile(`^\(\s*width\s*(<=|>=|<|>)\s*([\d.]+)px\s*\)$`)
	tagName      = regexp.MustCompile(`^[a-zA-Z][\w-]*`)
	tagAttribute = regexp.MustCompile(`([^\s=/"'>]+)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'>]+)))?`)
	lengthValue  = regexp.MustCompile(`^(-?[\d.]+)(px|em|rem)?$`)
	unitless     = regexp.MustCompile(`^[\d.]+$`)
	selectorName = regexp.MustCompile(`^[\w-]+`)
	voidElements = map[string]bool{"area": true, "base": true, "br": true, "col": true, "embed": true, "hr": true, "img": true, "input": true, "link": true, "meta": true, "source": true, "track": true, "wbr": true}
	inherited    = []string{"overflow-wrap", "word-break", "white-space", "letter-spacing"}
)

func matchingClose(text string, open int) int {
	depth := 0
	for i := open; i < len(text); i++ {
		switch text[i] {
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return len(text) - 1
}

func splitTopLevel(text string, separator func(byte) bool) []string {
	var parts []string
	depth, quote, start := 0, byte(0), 0
	for i := 0; i < len(text); i++ {
		switch c := text[i]; {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '(' || c == '[':
			depth++
		case c == ')' || c == ']':
			depth--
		case depth == 0 && separator(c):
			parts = append(parts, text[start:i])
			start = i + 1
		}
	}
	parts = append(parts, text[start:])
	return slices.DeleteFunc(parts, func(part string) bool { return strings.TrimSpace(part) == "" })
}

func byteIs(want byte) func(byte) bool { return func(c byte) bool { return c == want } }

func isSpace(c byte) bool { return c == ' ' || c == '\n' || c == '\t' }

func parseCSS(t *testing.T, css string, viewport float64, author bool) []cssRule {
	t.Helper()
	var rules []cssRule
	for i := 0; i < len(css); {
		open := strings.IndexByte(css[i:], '{')
		if open < 0 {
			break
		}
		open += i
		prelude := strings.TrimSpace(css[i:open])
		end := matchingClose(css, open)
		body := css[open+1 : end]
		i = end + 1
		if strings.HasPrefix(prelude, "@") {
			if strings.HasPrefix(prelude, "@media") && mediaApplies(t, strings.TrimPrefix(prelude, "@media"), viewport) {
				rules = append(rules, parseCSS(t, body, viewport, author)...)
			}
			continue
		}
		rule := cssRule{selectors: splitTopLevel(prelude, byteIs(',')), author: author}
		for _, part := range splitTopLevel(body, byteIs(';')) {
			property, value, ok := strings.Cut(part, ":")
			if !ok {
				t.Fatalf("declaration %q has no value", part)
			}
			value, important := strings.CutSuffix(strings.TrimSpace(value), "!important")
			rule.declarations = append(rule.declarations, cssDeclaration{strings.ToLower(strings.TrimSpace(property)), strings.TrimSpace(value), important})
		}
		rules = append(rules, rule)
	}
	return rules
}

func mediaApplies(t *testing.T, condition string, viewport float64) bool {
	t.Helper()
	for _, alternative := range strings.Split(condition, ",") {
		applies := true
		for _, feature := range strings.Split(strings.TrimSpace(alternative), " and ") {
			feature = strings.TrimSpace(feature)
			if bound := mediaBound.FindStringSubmatch(feature); bound != nil {
				limit, _ := strconv.ParseFloat(bound[2], 64)
				applies = applies && (bound[1] == "max-width" && viewport <= limit || bound[1] == "min-width" && viewport >= limit)
			} else if compare := mediaCompare.FindStringSubmatch(feature); compare != nil {
				limit, _ := strconv.ParseFloat(compare[2], 64)
				applies = applies && map[string]bool{"<": viewport < limit, ">": viewport > limit, "<=": viewport <= limit, ">=": viewport >= limit}[compare[1]]
			} else if !strings.HasPrefix(feature, "(prefers-") {
				t.Fatalf("media feature %q is unknown to the layout check", feature)
			}
		}
		if applies {
			return true
		}
	}
	return false
}

func parseHTML(page string) *htmlNode {
	root := &htmlNode{tag: "#document"}
	current := root
	for i := 0; i < len(page); {
		if page[i] != '<' {
			next := strings.IndexByte(page[i:], '<')
			if next < 0 {
				next = len(page) - i
			}
			if text := html.UnescapeString(page[i : i+next]); strings.TrimSpace(text) != "" {
				current.texts = append(current.texts, text)
			}
			i += next
			continue
		}
		if strings.HasPrefix(page[i:], "<!--") {
			i += strings.Index(page[i:], "-->") + len("-->")
			continue
		}
		end := tagEnd(page, i)
		raw := page[i+1 : end]
		i = end + 1
		switch {
		case strings.HasPrefix(raw, "!"):
		case strings.HasPrefix(raw, "/"):
			name := strings.ToLower(strings.TrimSpace(raw[1:]))
			for node := current; node != root; node = node.parent {
				if node.tag == name {
					current = node.parent
					break
				}
			}
		default:
			selfClosing := strings.HasSuffix(raw, "/")
			name := strings.ToLower(tagName.FindString(raw))
			node := &htmlNode{tag: name, attrs: map[string]string{}, parent: current}
			for _, attribute := range tagAttribute.FindAllStringSubmatch(strings.TrimSuffix(raw[len(name):], "/"), -1) {
				node.attrs[strings.ToLower(attribute[1])] = html.UnescapeString(attribute[2] + attribute[3] + attribute[4])
			}
			current.children = append(current.children, node)
			if name == "script" || name == "style" {
				closing := strings.Index(page[i:], "</"+name)
				node.texts = []string{page[i : i+closing]}
				i += closing
			}
			if !selfClosing && !voidElements[name] {
				current = node
			}
		}
	}
	return root
}

func tagEnd(page string, start int) int {
	quote := byte(0)
	for i := start; i < len(page); i++ {
		switch c := page[i]; {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '>':
			return i
		}
	}
	return len(page) - 1
}

func (n *htmlNode) find(match func(*htmlNode) bool) *htmlNode {
	if match(n) {
		return n
	}
	for _, child := range n.children {
		if found := child.find(match); found != nil {
			return found
		}
	}
	return nil
}

func (n *htmlNode) index() int { return slices.Index(n.parent.children, n) }

func splitSelector(selector string) (compounds []string, combinators []byte) {
	var buffer strings.Builder
	combinator := byte(0)
	flush := func() {
		if buffer.Len() > 0 {
			compounds, combinators = append(compounds, buffer.String()), append(combinators, combinator)
			buffer.Reset()
			combinator = ' '
		}
	}
	depth := 0
	for i := 0; i < len(selector); i++ {
		switch c := selector[i]; {
		case c == '(' || c == '[':
			depth++
			buffer.WriteByte(c)
		case c == ')' || c == ']':
			depth--
			buffer.WriteByte(c)
		case depth == 0 && isSpace(c):
			flush()
		case depth == 0 && (c == '>' || c == '+' || c == '~'):
			flush()
			combinator = c
		default:
			buffer.WriteByte(c)
		}
	}
	flush()
	return compounds, combinators
}

func selectorMatches(n *htmlNode, selector string) bool {
	compounds, combinators := splitSelector(strings.TrimSpace(selector))
	return len(compounds) > 0 && stepsMatch(n, compounds, combinators)
}

func selectorSpecificity(selector string) [3]int {
	compounds, _ := splitSelector(strings.TrimSpace(selector))
	var specificity [3]int
	for _, compound := range compounds {
		specificity = addSpecificity(specificity, compoundSpecificity(compound))
	}
	return specificity
}

func stepsMatch(n *htmlNode, compounds []string, combinators []byte) bool {
	last := len(compounds) - 1
	if n == nil || n.tag == "#document" || !compoundMatches(n, compounds[last]) {
		return false
	}
	if last == 0 {
		return true
	}
	rest, restCombinators := compounds[:last], combinators[:last]
	switch combinators[last] {
	case '>':
		return stepsMatch(n.parent, rest, restCombinators)
	case '+':
		return n.index() > 0 && stepsMatch(n.parent.children[n.index()-1], rest, restCombinators)
	case '~':
		return slices.ContainsFunc(n.parent.children[:n.index()], func(sibling *htmlNode) bool { return stepsMatch(sibling, rest, restCombinators) })
	}
	for ancestor := n.parent; ancestor != nil; ancestor = ancestor.parent {
		if stepsMatch(ancestor, rest, restCombinators) {
			return true
		}
	}
	return false
}

func anySelectorMatches(n *htmlNode, list string) bool {
	return slices.ContainsFunc(splitTopLevel(list, byteIs(',')), func(selector string) bool { return selectorMatches(n, selector) })
}

func compoundParts(compound string, visit func(kind byte, name, argument string)) {
	for i := 0; i < len(compound); {
		kind := compound[i]
		switch kind {
		case '*':
			i++
			continue
		case '[':
			end := matchingClose(compound, i)
			visit('[', compound[i+1:end], "")
			i = end + 1
			continue
		case '.', '#', ':':
			i++
			if kind == ':' && i < len(compound) && compound[i] == ':' {
				kind = '@'
				i++
			}
		default:
			kind = 't'
		}
		name := selectorName.FindString(compound[i:])
		i += len(name)
		argument := ""
		if i < len(compound) && compound[i] == '(' {
			end := matchingClose(compound, i)
			argument = compound[i+1 : end]
			i = end + 1
		}
		visit(kind, strings.ToLower(name), argument)
	}
}

func compoundMatches(n *htmlNode, compound string) bool {
	matches := true
	compoundParts(compound, func(kind byte, name, argument string) {
		switch kind {
		case 't':
			matches = matches && n.tag == name
		case '.':
			matches = matches && slices.Contains(strings.Fields(n.attrs["class"]), name)
		case '#':
			matches = matches && n.attrs["id"] == name
		case '[':
			attribute, want, exact := strings.Cut(name, "=")
			value, present := n.attrs[strings.TrimSpace(attribute)]
			matches = matches && present && (!exact || value == strings.Trim(want, `"'`))
		case '@':
			matches = false
		case ':':
			switch name {
			case "is", "where":
				matches = matches && anySelectorMatches(n, argument)
			case "not":
				matches = matches && !anySelectorMatches(n, argument)
			case "root":
				matches = matches && n.tag == "html"
			case "first-child":
				matches = matches && n.index() == 0
			case "last-child":
				matches = matches && n.index() == len(n.parent.children)-1
			}
		}
	})
	return matches
}

func addSpecificity(a, b [3]int) [3]int { return [3]int{a[0] + b[0], a[1] + b[1], a[2] + b[2]} }

func compoundSpecificity(compound string) [3]int {
	var specificity [3]int
	compoundParts(compound, func(kind byte, name, argument string) {
		switch {
		case kind == '#':
			specificity[0]++
		case kind == 't' || kind == '@':
			specificity[2]++
		case kind == ':' && (name == "is" || name == "not"):
			var highest [3]int
			for _, selector := range splitTopLevel(argument, byteIs(',')) {
				if inner := selectorSpecificity(selector); slices.Compare(inner[:], highest[:]) > 0 {
					highest = inner
				}
			}
			specificity = addSpecificity(specificity, highest)
		case kind == ':' && name == "where":
		default:
			specificity[1]++
		}
	})
	return specificity
}

func newPageLayout(t *testing.T, page string, viewport float64, extraCSS string) (*pageLayout, *htmlNode) {
	t.Helper()
	defaults, err := os.ReadFile("testdata/browser-defaults.css")
	if err != nil {
		t.Fatal(err)
	}
	document := parseHTML(page)
	style := document.find(func(n *htmlNode) bool { return n.tag == "style" })
	if style == nil {
		t.Fatal("the page has no style element")
	}
	rules := append(parseCSS(t, string(defaults), viewport, false), parseCSS(t, style.texts[0]+extraCSS, viewport, true)...)
	return &pageLayout{rules: rules, styles: map[*htmlNode]*computedStyle{}}, document
}

func (l *pageLayout) style(n *htmlNode) *computedStyle {
	if s, ok := l.styles[n]; ok {
		return s
	}
	parent := &computedStyle{props: map[string]string{}, custom: map[string]string{}, fontSize: 16}
	if n.parent != nil && n.parent.tag != "#document" {
		parent = l.style(n.parent)
	}
	var entries []cascadeEntry
	for _, rule := range l.rules {
		for _, selector := range rule.selectors {
			if !selectorMatches(n, selector) {
				continue
			}
			for _, d := range rule.declarations {
				entries = append(entries, cascadeEntry{d.important, rule.author, selectorSpecificity(selector), len(entries), d.property, d.value})
			}
		}
	}
	slices.SortStableFunc(entries, func(a, b cascadeEntry) int {
		if a.important != b.important {
			return map[bool]int{true: 1, false: -1}[a.important]
		}
		if a.author != b.author {
			return map[bool]int{true: 1, false: -1}[a.author]
		}
		if order := slices.Compare(a.specificity[:], b.specificity[:]); order != 0 {
			return order
		}
		return cmp.Compare(a.order, b.order)
	})
	s := &computedStyle{props: map[string]string{}, custom: maps.Clone(parent.custom), fontSize: parent.fontSize}
	for _, entry := range entries {
		if strings.HasPrefix(entry.property, "--") {
			s.custom[entry.property] = entry.value
		}
	}
	for _, property := range inherited {
		s.props[property] = parent.props[property]
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.property, "--") {
			continue
		}
		value := resolveVariables(entry.value, s.custom, 0)
		if value == "inherit" {
			value = parent.props[entry.property]
		}
		for property, longhand := range expandShorthand(entry.property, value) {
			s.props[property] = longhand
		}
	}
	if size, fixed := lengthOf(s.props["font-size"], parent.fontSize); fixed {
		s.fontSize = size
	}
	l.styles[n] = s
	return s
}

func resolveVariables(value string, custom map[string]string, depth int) string {
	start := strings.Index(value, "var(")
	if start < 0 || depth > 16 {
		return value
	}
	end := matchingClose(value, start+3)
	name, fallback, _ := strings.Cut(value[start+4:end], ",")
	replacement, ok := custom[strings.TrimSpace(name)]
	if !ok {
		replacement = fallback
	}
	return resolveVariables(value[:start]+strings.TrimSpace(replacement)+value[end+1:], custom, depth+1)
}

func boxSides(tokens []string) (right, left string) {
	switch len(tokens) {
	case 1:
		return tokens[0], tokens[0]
	case 2, 3:
		return tokens[1], tokens[1]
	case 4:
		return tokens[1], tokens[3]
	}
	return "0", "0"
}

func borderWidth(value string) string {
	for _, token := range splitTopLevel(value, isSpace) {
		if _, fixed := lengthOf(token, 16); fixed {
			return token
		}
		if slices.Contains([]string{"solid", "dashed", "dotted", "double"}, token) {
			return "3px"
		}
	}
	return "0"
}

func expandShorthand(property, value string) map[string]string {
	tokens := splitTopLevel(value, isSpace)
	switch property {
	case "padding", "margin":
		right, left := boxSides(tokens)
		return map[string]string{property + "-right": right, property + "-left": left}
	case "border-width":
		right, left := boxSides(tokens)
		return map[string]string{"border-right-width": right, "border-left-width": left}
	case "padding-inline", "margin-inline":
		side := strings.TrimSuffix(property, "-inline")
		return map[string]string{side + "-left": tokens[0], side + "-right": tokens[len(tokens)-1]}
	case "border", "border-inline":
		return map[string]string{"border-right-width": borderWidth(value), "border-left-width": borderWidth(value)}
	case "border-left", "border-right":
		return map[string]string{property + "-width": borderWidth(value)}
	case "font":
		for _, token := range tokens {
			size, _, _ := strings.Cut(token, "/")
			if lengthValue.MatchString(size) && !unitless.MatchString(size) {
				return map[string]string{"font-size": size}
			}
		}
		return nil
	case "gap":
		return map[string]string{"column-gap": tokens[len(tokens)-1]}
	case "flex-flow":
		expanded := map[string]string{}
		for _, token := range tokens {
			if strings.Contains(token, "wrap") {
				expanded["flex-wrap"] = token
			} else {
				expanded["flex-direction"] = token
			}
		}
		return expanded
	case "grid-area":
		parts := strings.Split(value, "/")
		if len(parts) == 4 {
			return map[string]string{"grid-column": parts[1] + "/" + parts[3]}
		}
		return map[string]string{"grid-column": parts[min(1, len(parts)-1)]}
	}
	return map[string]string{property: value}
}

func lengthOf(value string, fontSize float64) (float64, bool) {
	value = strings.TrimSpace(value)
	if match := lengthValue.FindStringSubmatch(value); match != nil {
		number, err := strconv.ParseFloat(match[1], 64)
		switch {
		case err != nil || match[2] == "" && number != 0:
			return 0, false
		case match[2] == "em":
			return number * fontSize, true
		case match[2] == "rem":
			return number * 16, true
		}
		return number, true
	}
	function, arguments, ok := strings.Cut(strings.TrimSuffix(value, ")"), "(")
	if !ok {
		return 0, false
	}
	var fixed []float64
	shrinks := false
	for _, argument := range splitTopLevel(arguments, func(c byte) bool { return c == ',' || function == "calc" && c == '+' }) {
		length, ok := lengthOf(argument, fontSize)
		if ok {
			fixed = append(fixed, length)
		}
		shrinks = shrinks || !ok
	}
	switch {
	case function == "env":
		return 0, true
	case function == "max" && len(fixed) > 0:
		return slices.Max(fixed), true
	case function == "min" && !shrinks && len(fixed) > 0:
		return slices.Min(fixed), true
	case function == "calc":
		total := 0.0
		for _, length := range fixed {
			total += length
		}
		return total, true
	}
	return 0, false
}

func (l *pageLayout) length(s *computedStyle, property string) float64 {
	length, _ := lengthOf(s.props[property], s.fontSize)
	return length
}

func (l *pageLayout) frame(s *computedStyle) float64 {
	frame := 0.0
	for _, property := range []string{"padding-left", "padding-right", "border-left-width", "border-right-width"} {
		frame += l.length(s, property)
	}
	return frame + max(0, l.length(s, "margin-left")) + max(0, l.length(s, "margin-right"))
}

func (l *pageLayout) textWidth(s *computedStyle, text string) float64 {
	glyph := s.fontSize + l.length(s, "letter-spacing")
	switch {
	case s.props["white-space"] == "nowrap" || strings.HasPrefix(s.props["white-space"], "pre"):
		return float64(utf8.RuneCountInString(strings.TrimSpace(text))) * glyph
	case s.props["overflow-wrap"] == "anywhere" || strings.HasPrefix(s.props["word-break"], "break-"):
		return glyph
	}
	widest := 0
	for _, word := range strings.Fields(text) {
		widest = max(widest, utf8.RuneCountInString(word))
	}
	return float64(widest) * glyph
}

func gridTracks(s *computedStyle) []float64 {
	var tracks []float64
	for _, token := range splitTopLevel(s.props["grid-template-columns"], isSpace) {
		if inner, ok := strings.CutPrefix(token, "repeat("); ok {
			times, pattern, _ := strings.Cut(strings.TrimSuffix(inner, ")"), ",")
			count, err := strconv.Atoi(strings.TrimSpace(times))
			if err != nil {
				count = 1
			}
			for repeat := 0; repeat < count; repeat++ {
				for _, track := range splitTopLevel(pattern, isSpace) {
					tracks = append(tracks, trackMinimum(track, s.fontSize))
				}
			}
			continue
		}
		tracks = append(tracks, trackMinimum(token, s.fontSize))
	}
	if len(tracks) == 0 {
		tracks = []float64{0}
	}
	return tracks
}

func trackMinimum(track string, fontSize float64) float64 {
	if inner, ok := strings.CutPrefix(track, "minmax("); ok {
		track = splitTopLevel(strings.TrimSuffix(inner, ")"), byteIs(','))[0]
	}
	length, _ := lengthOf(track, fontSize)
	return length
}

func (l *pageLayout) minWidth(n *htmlNode) float64 {
	s := l.style(n)
	if s.props["display"] == "none" || s.props["position"] == "absolute" || s.props["position"] == "fixed" {
		return 0
	}
	content := 0.0
	for _, text := range n.texts {
		content = max(content, l.textWidth(s, text))
	}
	var widths []float64
	var spans []bool
	for _, child := range n.children {
		if width := l.minWidth(child); width > 0 {
			column := strings.ReplaceAll(l.style(child).props["grid-column"], " ", "")
			widths, spans = append(widths, width), append(spans, column == "1/-1")
		}
	}
	gap := l.length(s, "column-gap")
	sum := gap * float64(max(len(widths)-1, 0))
	for _, width := range widths {
		sum += width
	}
	switch display := s.props["display"]; {
	case strings.HasSuffix(display, "grid"):
		tracks := gridTracks(s)
		single, spanning := 0.0, 0.0
		for i, width := range widths {
			if spans[i] {
				spanning = max(spanning, width)
			} else {
				single = max(single, width)
			}
		}
		rows := gap * float64(len(tracks)-1)
		for _, track := range tracks {
			rows += max(track, single)
		}
		content = max(content, spanning, rows)
	case strings.HasSuffix(display, "flex") && !strings.HasPrefix(s.props["flex-direction"], "column") && !strings.HasPrefix(s.props["flex-wrap"], "wrap"), display == "table-row":
		content = max(content, sum)
	default:
		for _, width := range widths {
			content = max(content, width)
		}
	}
	return max(l.length(s, "width"), l.length(s, "min-width"), content+l.frame(s))
}

func availableWidth(l *pageLayout, n *htmlNode, viewport float64) float64 {
	for ancestor := n.parent; ancestor != nil && ancestor.tag != "#document"; ancestor = ancestor.parent {
		viewport -= l.frame(l.style(ancestor))
	}
	return viewport
}

func sessionsOverflow(t *testing.T, page string, viewport float64, extraCSS string) (need, available float64) {
	t.Helper()
	layout, document := newPageLayout(t, page, viewport, extraCSS)
	section := document.find(func(n *htmlNode) bool { return n.tag == "section" && n.attrs["id"] == "sessions" })
	if section == nil {
		t.Fatal("the page has no sessions section")
	}
	return layout.minWidth(section), availableWidth(layout, section, viewport)
}

func TestLayoutCheckReadsTheCascade(t *testing.T) {
	page := statisticsPageOf(t, newStatisticsServer(t, Schedule{}, fullStatistics()...), "")
	layout, document := newPageLayout(t, page, 360, "")
	section := document.find(func(n *htmlNode) bool { return n.attrs["id"] == "sessions" })
	if got := layout.style(section); got.props["padding-left"] != "14px" || got.props["border-left-width"] != "1px" {
		t.Errorf("narrow band = %v", got.props)
	}
	wide, document := newPageLayout(t, page, 1200, "")
	if got := wide.style(document.find(func(n *htmlNode) bool { return n.attrs["id"] == "sessions" })).props["padding-left"]; got != "20px" {
		t.Errorf("wide band padding = %q", got)
	}
	if got := availableWidth(layout, section, 360); math.Abs(got-328) > 0.01 {
		t.Errorf("width for the band = %v, want 328", got)
	}
}
