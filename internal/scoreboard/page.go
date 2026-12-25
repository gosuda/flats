package scoreboard

import (
	"regexp"
	"strings"
	"unicode"
)

// item is one entry of a page that a row can name: a numbered rule, a success
// criterion or a statement.
type item struct {
	under  string // path of headings below the page title
	number string // number of a rule, first cell of a criterion
	line   int
	text   string // without Markdown marks
}

// page is what the scoreboard reads from one Markdown page.
type page struct {
	path         string
	status       string
	headings     map[string]int // how often each path of headings occurs
	rules        []item
	criteria     []item
	statements   map[string][]item
	below        map[int]string // what stands below the first paragraph of an item, by the line it starts on
	currentState string
}

var (
	statusRE    = regexp.MustCompile(`(?i)^Status: *(partly implemented|implemented|planned|proposed)\b`)
	fenceRE     = regexp.MustCompile("^\\s*(`{3,}|~{3,})")
	headingRE   = regexp.MustCompile(`^(#{1,6}) +(.*?)\s*$`)
	ruleRE      = regexp.MustCompile(`^(\d+[a-z]?)[.)]\s`)
	listItemRE  = regexp.MustCompile(`^([-*+]|\d+[a-z]?[.)])\s+`)
	nestedRE    = regexp.MustCompile(`^\s*([-*+]|\d+[a-z]?[.)])\s`)
	tableRuleRE = regexp.MustCompile(`^\|[ :-]*-[-| :]*$`)
	markerRE    = regexp.MustCompile(`^\s*([-*+]|\d+[a-z]?[.)])\s+`)
	linkRE      = regexp.MustCompile(`!?\[([^\]]*)\]\([^)]*\)`)
	codeSpanRE  = regexp.MustCompile("`+[^`]+`+")
)

// blockKind is the block that the lines of a page are in.
type blockKind int

const (
	noBlock blockKind = iota
	paragraph
	listItem
	tableRow
)

// pageParser reads a page line by line.
type pageParser struct {
	page    *page
	lines   []string
	heading []string // headings by level, the page title at 0
	fence   string
	block   blockKind
	content int // column where the text of the current list item starts, or 0
	item    int // line of the last item of the section, or 0
	end     int // index of the line after the first paragraph of that item
	state   []string
}

func parsePage(path, src string) *page {
	p := &pageParser{
		page:  &page{path: path, headings: map[string]int{}, statements: map[string][]item{}, below: map[int]string{}},
		lines: strings.Split(src, "\n"),
	}
	for i, line := range p.lines {
		p.line(i, line)
	}
	for at, text := range p.page.below {
		p.page.below[at] = plainText(text)
	}
	p.page.currentState = plainText(strings.Join(p.state, " "))
	return p.page
}

func (p *pageParser) line(i int, line string) {
	if m := fenceRE.FindStringSubmatch(line); m != nil || p.fence != "" {
		switch {
		case p.fence == "":
			p.fence = m[1]
			if _, nested := p.indent(line); !nested {
				p.content = 0
			}
		case m != nil && strings.HasPrefix(strings.TrimSpace(line), p.fence):
			p.fence = ""
		}
		p.more(i, line)
		return
	}
	if m := headingRE.FindStringSubmatch(line); m != nil {
		p.enter(len(m[1]), m[2])
		return
	}
	if p.page.status == "" && len(p.heading) <= 1 {
		if m := statusRE.FindStringSubmatch(line); m != nil {
			p.page.status = strings.ToLower(m[1])
		}
	}
	under := p.under()
	if under == "" {
		return
	}
	if strings.EqualFold(p.heading[1], "Current state") {
		p.state = append(p.state, line)
	}
	p.statement(i, line, under)
}

// enter starts the section of a heading of the given level.
func (p *pageParser) enter(level int, text string) {
	for len(p.heading) < level {
		p.heading = append(p.heading, "")
	}
	p.heading = append(p.heading[:level-1], text)
	p.block, p.content, p.item = noBlock, 0, 0
	if under := p.under(); under != "" {
		p.page.headings[under]++
	}
}

// under is the path of headings below the page title.
func (p *pageParser) under() string {
	if len(p.heading) < 2 {
		return ""
	}
	var path []string
	for _, h := range p.heading[1:] {
		if h != "" {
			path = append(path, h)
		}
	}
	return strings.Join(path, " > ")
}

// indent counts the spaces before a line, and reports whether they make it
// part of the current list item. Up to three spaces change nothing else.
func (p *pageParser) indent(line string) (spaces int, nested bool) {
	spaces = len(line) - len(strings.TrimLeft(line, " "))
	return spaces, spaces > 3 || p.content > 0 && spaces >= p.content || strings.HasPrefix(line[spaces:], "\t")
}

// more keeps line i when it stands below the first paragraph of an item. A code
// block belongs to the item before it, because it is no item itself.
func (p *pageParser) more(i int, line string) {
	if p.item > 0 && i >= p.end {
		p.page.below[p.item] += line + "\n"
	}
}

// statement records the block that starts on line i, if one does.
func (p *pageParser) statement(i int, line, under string) {
	if strings.TrimSpace(line) == "" {
		p.block = noBlock
		return
	}
	spaces, nested := p.indent(line)
	if nested {
		p.more(i, line)
		return
	}
	line = line[spaces:]
	all := p.page.statements
	switch {
	case tableRuleRE.MatchString(line):
		if n := len(all[under]); n > 0 && p.block == tableRow {
			all[under] = all[under][:n-1] // the header
			p.dropCriterion(under)
		}
		p.block = tableRow
	case strings.HasPrefix(line, "|"):
		p.block, p.content = tableRow, 0
		p.item, p.end = i+1, i+1
		cells := tableCells(line)
		all[under] = append(all[under], item{under: under, line: i + 1, text: plainCells(cells)})
		if p.inSection("Success criteria") {
			p.page.criteria = append(p.page.criteria, item{under: under, number: strings.TrimSpace(cells[0]), line: i + 1, text: plainCells(cells[1:])})
		}
	case listItemRE.MatchString(line):
		p.block, p.content = listItem, spaces+len(listItemRE.FindString(line))
		it := p.start(i, under)
		all[under] = append(all[under], it)
		if m := ruleRE.FindStringSubmatch(line); m != nil && !p.inSection("Open questions") {
			it.number = m[1]
			p.page.rules = append(p.page.rules, it)
		}
	case p.block != paragraph && p.block != listItem:
		p.block, p.content = paragraph, 0
		all[under] = append(all[under], p.start(i, under))
	default:
		p.more(i, line)
	}
}

// dropCriterion removes the header row of a table of success criteria.
func (p *pageParser) dropCriterion(under string) {
	if n := len(p.page.criteria); n > 0 && p.page.criteria[n-1].under == under && p.inSection("Success criteria") {
		p.page.criteria = p.page.criteria[:n-1]
	}
}

// inSection reports whether the current section, or one it is part of, has
// the given heading.
func (p *pageParser) inSection(heading string) bool {
	for _, h := range p.heading[1:] {
		if strings.EqualFold(h, heading) {
			return true
		}
	}
	return false
}

// start is the item that starts on line i. Its text is its first paragraph.
func (p *pageParser) start(i int, under string) item {
	parts := []string{p.lines[i]}
	for _, l := range p.lines[i+1:] {
		if strings.TrimSpace(l) == "" || nestedRE.MatchString(l) || fenceRE.MatchString(l) || strings.HasPrefix(l, "#") || strings.HasPrefix(strings.TrimSpace(l), "|") {
			break
		}
		parts = append(parts, strings.TrimSpace(l))
	}
	p.item, p.end = i+1, i+len(parts)
	return item{under: under, line: i + 1, text: plainText(strings.Join(parts, " "))}
}

// tableCells splits a table row at its unescaped bars.
func tableCells(line string) []string {
	line = strings.TrimPrefix(strings.TrimSpace(line), "|")
	if strings.HasSuffix(line, "|") && !strings.HasSuffix(line, `\|`) {
		line = strings.TrimSuffix(line, "|")
	}
	var cells []string
	start := 0
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case '\\':
			i++
		case '|':
			cells = append(cells, line[start:i])
			start = i + 1
		}
	}
	return append(cells, line[start:])
}

func plainCells(cells []string) string {
	plain := make([]string, len(cells))
	for i, c := range cells {
		plain[i] = plainText(c)
	}
	return strings.Join(plain, " | ")
}

// plainText removes the list marker and the Markdown marks of a text and
// joins its white space. The content of code spans stays as it is.
func plainText(s string) string {
	s = markerRE.ReplaceAllString(s, "")
	var code []string
	s = codeSpanRE.ReplaceAllStringFunc(s, func(span string) string {
		code = append(code, strings.Trim(span, "`"))
		return string(codeMark)
	})
	s = linkRE.ReplaceAllString(s, "$1")
	s = strings.NewReplacer("**", "", "__", "").Replace(s)
	s = dropEmphasis(s)
	for _, c := range code {
		s = strings.Replace(s, string(codeMark), c, 1)
	}
	return strings.Join(strings.Fields(s), " ")
}

// codeMark stands for a code span while the marks around it are removed.
const codeMark = '\uE000'

// dropEmphasis removes the stars that open or close emphasis and keeps the
// others, such as the one in "2 * 3".
func dropEmphasis(s string) string {
	r := []rune(s)
	var b strings.Builder
	at := func(i int) rune {
		if i < 0 || i >= len(r) {
			return ' '
		}
		return r[i]
	}
	inWord := func(c rune) bool {
		return c == '*' || c == '_' || unicode.IsLetter(c) || unicode.IsDigit(c)
	}
	for i, c := range r {
		before, after := at(i-1), at(i+1)
		opens := !inWord(before) && !unicode.IsSpace(after)
		closes := !unicode.IsSpace(before) && !inWord(after)
		if c != '*' || !opens && !closes {
			b.WriteRune(c)
		}
	}
	return b.String()
}
