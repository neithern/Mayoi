package main

import (
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
	east "github.com/yuin/goldmark/extension/ast"
)

// isLaTeXPath reports whether a file is LaTeX by its extension.
func isLaTeXPath(path string) bool {
	ext := filepath.Ext(path)
	return strings.EqualFold(ext, ".tex") || strings.EqualFold(ext, ".latex") || strings.EqualFold(ext, ".ltx")
}

// isLaTeX reports whether a document is LaTeX, by its path or chosen
// language.
func isLaTeX(d *document) bool {
	if d.path != "" && isLaTeXPath(d.path) {
		return true
	}
	if d.hl == nil {
		return false
	}
	l := d.hl.Lexer()
	return l != nil && strings.EqualFold(l.Config().Name, "tex")
}

// inlineTone is a semantic text color set by LaTeX's \color or \textcolor,
// mapped to the active theme's palette when painted.
const (
	toneNone uint8 = iota
	toneRed
	toneBlue
	toneGreen
	toneOrange
	toneMuted
)

type latexMacro struct {
	args int
	body string
}

type latexLabel struct {
	number string
	kind   string // section, equation, figure, table, theorem
	anchor string
}

type latexCite struct {
	label  string
	anchor string
}

type latexFootnote struct {
	index int
	runs  []markdownInline
	line  int
}

type latexStyle struct {
	bold      bool
	italic    bool
	code      bool
	underline bool
	strike    bool
	small     bool
	script    int8
	tone      uint8
}

// parseLaTeX parses a LaTeX source into the same blocks the Markdown
// Reading view renders: title, authors, abstract, numbered sections, lists,
// tables, figures, display and inline math via MathJax, citations,
// cross-references, code blocks and footnotes.
func parseLaTeX(source []byte, path, root string, alive func() bool, cache *markdownCache) []markdownBlock {
	if cache == nil {
		cache = &markdownCache{}
	}
	if cache.images == nil {
		cache.images = map[markdownImageKey]markdownInline{}
	}
	if cache.code == nil {
		cache.code = map[[2]string][]markdownInline{}
	}
	if cache.formulas == nil {
		cache.formulas = map[mathKey]*mathFormula{}
	}

	p := &latexParser{
		src:       string(source),
		path:      path,
		root:      root,
		alive:     alive,
		cache:     cache,
		usedImg:   map[markdownImageKey]bool{},
		usedCode:  map[[2]string]bool{},
		usedMath:  map[mathKey]bool{},
		macros:    map[string]latexMacro{},
		labels:    map[string]latexLabel{},
		cites:     map[string]latexCite{},
		lineStart: latexLineStarts(source),
	}

	blocks := p.parse()

	// Drop cache entries this parse did not use, matching parseMarkdown.
	for k := range cache.images {
		if !p.usedImg[k] {
			delete(cache.images, k)
		}
	}
	for k := range cache.code {
		if !p.usedCode[k] {
			delete(cache.code, k)
		}
	}
	for k := range cache.formulas {
		if !p.usedMath[k] {
			delete(cache.formulas, k)
		}
	}

	return blocks
}

func latexLineStarts(src []byte) []int {
	starts := []int{0}
	for i := 0; i < len(src); i++ {
		if src[i] == '\n' {
			starts = append(starts, i+1)
		}
	}
	return starts
}

type latexParser struct {
	src       string
	path      string
	root      string
	alive     func() bool
	cache     *markdownCache
	usedImg   map[markdownImageKey]bool
	usedCode  map[[2]string]bool
	usedMath  map[mathKey]bool
	macros    map[string]latexMacro
	labels    map[string]latexLabel
	cites     map[string]latexCite
	lineStart []int

	// Metadata gathered from preamble or before \maketitle.
	title     string
	titlePos  int
	author    string
	authorPos int
	date      string
	datePos   int

	// Running counters during pass 2.
	secNum         [4]int // chapter/part, section, subsection, subsubsection
	inAppendix     bool
	eqNum          int
	figNum         int
	tabNum         int
	thmNums        map[string]int
	bibNum         int
	footnotes      []latexFootnote
	pendingAnchors []string // anchors waiting for the next block if emitted before content
	blocks         []markdownBlock
	macroDepth     int
}

func labelAnchor(key string) string { return "label:" + strings.ToLower(key) }
func citeAnchor(key string) string  { return "cite:" + strings.ToLower(key) }

func (p *latexParser) takePendingAnchors(anchors []string) []string {
	if len(p.pendingAnchors) == 0 {
		return anchors
	}
	anchors = append(anchors, p.pendingAnchors...)
	p.pendingAnchors = nil
	return anchors
}

func (p *latexParser) lineOf(pos int) int {
	if pos <= 0 {
		return 0
	}
	i := sort.SearchInts(p.lineStart, pos+1) - 1
	return max(0, i)
}

func (p *latexParser) isAlive() bool {
	return p.alive == nil || p.alive()
}

func (p *latexParser) formula(tex string, display bool) *mathFormula {
	if p.cache == nil || !p.cache.math {
		return nil
	}
	key := mathKey{tex: tex, display: display}
	p.usedMath[key] = true
	if f, ok := p.cache.formulas[key]; ok {
		return f
	}
	if !p.isAlive() {
		return nil
	}
	f := renderMath(tex, display)
	p.cache.formulas[key] = f
	return f
}

func (p *latexParser) loadPicture(dest string) markdownInline {
	// LaTeX allows omitting the file extension in \includegraphics{fig1}.
	candidates := []string{dest}
	if filepath.Ext(dest) == "" {
		for _, ext := range []string{".png", ".jpg", ".jpeg", ".svg", ".webp", ".gif", ".bmp"} {
			candidates = append(candidates, dest+ext)
		}
	}
	for _, cand := range candidates {
		img := markdownPicture(p.cache, p.usedImg, p.path, p.root, cand)
		if img.bitmap != nil {
			img.image = cand
			return img
		}
	}
	return markdownInline{image: dest, text: filepath.Base(dest)}
}

func (p *latexParser) parse() []markdownBlock {
	// Locate \begin{document} ... \end{document} if present.
	bodyStart, bodyEnd := 0, len(p.src)
	if start, end, ok := findDocumentBody(p.src); ok {
		p.scanPreamble(p.src[:start])
		bodyStart, bodyEnd = start, end
	} else {
		// Fragment without \begin{document}: still scan top-level macros/meta.
		p.scanPreamble(p.src)
	}

	body := p.src[bodyStart:bodyEnd]

	// Pass 1: collect labels, section/equation/figure/table numbers, and \bibitem keys.
	p.prescan(body)

	// Pass 2: render blocks.
	p.thmNums = map[string]int{}
	p.parseBlocks(body, bodyStart, 0, ui.Start, latexStyle{})

	// Emit collected footnotes at the end of the document, as Markdown does.
	if len(p.footnotes) > 0 {
		p.blocks = append(p.blocks, markdownBlock{kind: markdownRule, line: p.lineOf(bodyEnd)})
		for _, fn := range p.footnotes {
			runs := append([]markdownInline(nil), fn.runs...)
			runs = append(runs, markdownInline{
				text: " ↩",
				link: "#" + markdownFootnoteRef(fn.index, 0),
			})
			p.blocks = append(p.blocks, markdownBlock{
				kind:        markdownParagraph,
				runs:        markdownMerge(runs),
				marker:      strconv.Itoa(fn.index) + ".",
				markerWidth: 1.5,
				footnote:    true,
				anchors:     []string{"user-content-fn-" + strconv.Itoa(fn.index)},
				line:        fn.line,
			})
		}
	}

	return p.blocks
}

// findDocumentBody finds the inner byte range of \begin{document}...\end{document},
// skipping % comments.
func findDocumentBody(src string) (start, end int, ok bool) {
	sc := texScanner{s: src}
	for sc.pos < len(src) {
		if src[sc.pos] == '%' {
			sc.skipComment()
			continue
		}
		if src[sc.pos] == '\\' {
			cmd := sc.readCommand()
			if cmd == "begin" {
				sc.skipInlineSpaces()
				if env, okEnv := sc.readGroup(); okEnv && strings.TrimSpace(env) == "document" {
					start = sc.pos
					// Find matching \end{document} outside comments.
					end = len(src)
					for sc.pos < len(src) {
						if src[sc.pos] == '%' {
							sc.skipComment()
							continue
						}
						if src[sc.pos] == '\\' {
							ePos := sc.pos
							c := sc.readCommand()
							if c == "end" {
								sc.skipInlineSpaces()
								if eEnv, okEnd := sc.readGroup(); okEnd && strings.TrimSpace(eEnv) == "document" {
									end = ePos
									break
								}
							}
							continue
						}
						sc.pos++
					}
					return start, end, true
				}
			}
			continue
		}
		sc.pos++
	}
	return 0, len(src), false
}

// scanPreamble extracts document class, simple macros, and metadata from the preamble.
func (p *latexParser) scanPreamble(preamble string) {
	sc := texScanner{s: preamble}
	for sc.pos < len(preamble) {
		if preamble[sc.pos] == '%' {
			sc.skipComment()
			continue
		}
		if preamble[sc.pos] != '\\' {
			sc.pos++
			continue
		}
		cmdPos := sc.pos
		cmd := sc.readCommand()
		switch cmd {
		case "title":
			sc.skipSpaces()
			sc.readOptArg()
			sc.skipSpaces()
			if v, ok := sc.readGroup(); ok {
				p.title, p.titlePos = v, cmdPos
			}
		case "author":
			sc.skipSpaces()
			sc.readOptArg()
			sc.skipSpaces()
			if v, ok := sc.readGroup(); ok {
				p.author, p.authorPos = v, cmdPos
			}
		case "date":
			sc.skipSpaces()
			if v, ok := sc.readGroup(); ok {
				p.date, p.datePos = v, cmdPos
			}
		case "newcommand", "renewcommand", "providecommand":
			sc.skipStar()
			sc.skipSpaces()
			var name string
			if g, ok := sc.readGroup(); ok {
				name = strings.TrimPrefix(strings.TrimSpace(g), "\\")
			} else if sc.pos < len(preamble) && preamble[sc.pos] == '\\' {
				name = sc.readCommand()
			}
			sc.skipSpaces()
			nargs := 0
			if opt, ok := sc.readOptArg(); ok {
				nargs, _ = strconv.Atoi(strings.TrimSpace(opt))
				sc.skipSpaces()
				// Optional default value for first arg.
				sc.readOptArg()
				sc.skipSpaces()
			}
			if body, ok := sc.readGroup(); ok && name != "" && !isBuiltinLatexLogo(name) {
				p.macros[name] = latexMacro{args: nargs, body: body}
			}
		case "def":
			sc.skipSpaces()
			if sc.pos < len(preamble) && preamble[sc.pos] == '\\' {
				name := sc.readCommand()
				sc.skipSpaces()
				// Skip parameter text like #1#2 until '{'.
				nargs := 0
				for sc.pos < len(preamble) && preamble[sc.pos] != '{' && preamble[sc.pos] != '\n' {
					if preamble[sc.pos] == '#' && sc.pos+1 < len(preamble) && preamble[sc.pos+1] >= '1' && preamble[sc.pos+1] <= '9' {
						n := int(preamble[sc.pos+1] - '0')
						if n > nargs {
							nargs = n
						}
						sc.pos += 2
						continue
					}
					sc.pos++
				}
				if body, ok := sc.readGroup(); ok && name != "" && !isBuiltinLatexLogo(name) && !strings.Contains(body, `\kern`) && !strings.Contains(body, `\lower`) {
					p.macros[name] = latexMacro{args: nargs, body: body}
				}
			}
		}
	}
}

func isBuiltinLatexLogo(name string) bool {
	switch name {
	case "LaTeX", "TeX", "BibTeX", "LaTeXe":
		return true
	}
	return false
}

func (p *latexParser) addLabels(content, num, kind string) {
	for _, key := range extractLabels(content) {
		p.labels[key] = latexLabel{
			number: num,
			kind:   kind,
			anchor: labelAnchor(key),
		}
	}
}

// prescan walks the document body to resolve section/equation/figure/table/theorem
// labels and bibliography keys before rendering blocks.
func (p *latexParser) prescan(body string) {
	sc := texScanner{s: body}
	var sec [4]int
	inApp := false
	eqN, figN, tabN, bibN := 0, 0, 0, 0
	thmN := map[string]int{}
	curNum, curKind := "", ""

	for sc.pos < len(body) {
		if body[sc.pos] == '%' {
			sc.skipComment()
			continue
		}
		if body[sc.pos] != '\\' {
			sc.pos++
			continue
		}
		cmd := sc.readCommand()
		switch cmd {
		case "appendix":
			inApp = true
			sec[1], sec[2], sec[3] = 0, 0, 0
		case "part", "chapter", "section", "subsection", "subsubsection":
			starred := sc.skipStar()
			sc.skipSpaces()
			sc.readOptArg()
			sc.skipSpaces()
			sc.readGroup()
			if starred {
				continue
			}
			switch cmd {
			case "part", "chapter":
				sec[0]++
				sec[1], sec[2], sec[3] = 0, 0, 0
				curNum, curKind = strconv.Itoa(sec[0]), cmd
			case "section":
				sec[1]++
				sec[2], sec[3] = 0, 0
				curNum, curKind = formatSectionNum(sec, 1, inApp), "section"
			case "subsection":
				sec[2]++
				sec[3] = 0
				curNum, curKind = formatSectionNum(sec, 2, inApp), "section"
			case "subsubsection":
				sec[3]++
				curNum, curKind = formatSectionNum(sec, 3, inApp), "section"
			}
		case "label":
			sc.skipSpaces()
			if key, ok := sc.readGroup(); ok {
				if key = strings.TrimSpace(key); key != "" && curNum != "" {
					p.labels[key] = latexLabel{
						number: curNum,
						kind:   curKind,
						anchor: labelAnchor(key),
					}
				}
			}
		case "bibitem":
			sc.skipSpaces()
			opt, hasOpt := sc.readOptArg()
			sc.skipSpaces()
			if key, ok := sc.readGroup(); ok {
				key = strings.TrimSpace(key)
				bibN++
				lbl := strconv.Itoa(bibN)
				if hasOpt && strings.TrimSpace(opt) != "" {
					lbl = strings.TrimSpace(opt)
				}
				if key != "" {
					p.cites[key] = latexCite{
						label:  lbl,
						anchor: citeAnchor(key),
					}
				}
			}
		case "begin":
			sc.skipSpaces()
			env, ok := sc.readGroup()
			if !ok {
				continue
			}
			env = strings.TrimSpace(env)
			switch env {
			case "equation", "align", "gather", "multline", "eqnarray":
				if content, _, found := sc.readEnvironment(env); found {
					eqN++
					p.addLabels(content, strconv.Itoa(eqN), "equation")
				}
			case "figure", "figure*":
				if content, _, found := sc.readEnvironment(env); found {
					figN++
					p.addLabels(content, strconv.Itoa(figN), "figure")
				}
			case "table", "table*":
				if content, _, found := sc.readEnvironment(env); found {
					tabN++
					p.addLabels(content, strconv.Itoa(tabN), "table")
				}
			default:
				if isTheoremEnv(env) && !strings.HasSuffix(env, "*") {
					if content, _, found := sc.readEnvironment(env); found {
						thmN[env]++
						p.addLabels(content, strconv.Itoa(thmN[env]), env)
					}
				}
			}
		}
	}
}

func formatSectionNum(sec [4]int, depth int, inAppendix bool) string {
	first := strconv.Itoa(sec[1])
	if inAppendix && sec[1] >= 1 && sec[1] <= 26 {
		first = string(rune('A' + sec[1] - 1))
	}
	switch depth {
	case 1:
		return first
	case 2:
		return fmt.Sprintf("%s.%d", first, sec[2])
	case 3:
		return fmt.Sprintf("%s.%d.%d", first, sec[2], sec[3])
	}
	return first
}

var labelRe = regexp.MustCompile(`\\label\{([^{}]+)\}`)

func extractLabels(s string) []string {
	matches := labelRe.FindAllStringSubmatch(s, -1)
	if len(matches) == 0 {
		return nil
	}
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		if k := strings.TrimSpace(m[1]); k != "" {
			out = append(out, k)
		}
	}
	return out
}

func isTheoremEnv(env string) bool {
	base := strings.TrimSuffix(env, "*")
	switch base {
	case "theorem", "lemma", "proposition", "corollary", "definition", "example", "remark", "note", "claim", "assumption", "conjecture":
		return true
	}
	return false
}

// parseBlocks parses a block-level LaTeX region into markdownBlocks.
func (p *latexParser) parseBlocks(src string, base int, quote int, align ui.Align, st latexStyle) {
	sc := texScanner{s: src}
	var paraBuf strings.Builder
	paraPos := -1

	flushPara := func() {
		if paraBuf.Len() == 0 {
			paraPos = -1
			return
		}
		raw := strings.TrimSpace(paraBuf.String())
		paraBuf.Reset()
		pos := paraPos
		paraPos = -1
		if raw == "" {
			return
		}
		p.emitParagraph(raw, pos, quote, align, st)
	}

	for sc.pos < len(src) {
		if !p.isAlive() {
			return
		}
		ch := src[sc.pos]

		// Comments: skip to end of line.
		if ch == '%' {
			sc.skipComment()
			continue
		}

		// Blank line separates paragraphs.
		if ch == '\n' {
			sc.pos++
			nl := 1
			for sc.pos < len(src) {
				if src[sc.pos] == ' ' || src[sc.pos] == '\t' || src[sc.pos] == '\r' {
					sc.pos++
					continue
				}
				if src[sc.pos] == '\n' {
					nl++
					sc.pos++
					continue
				}
				if src[sc.pos] == '%' {
					sc.skipComment()
					continue
				}
				break
			}
			if nl >= 2 {
				flushPara()
			} else if paraBuf.Len() > 0 {
				paraBuf.WriteByte(' ')
			}
			continue
		}

		// Display math $$...$$
		if ch == '$' && sc.pos+1 < len(src) && src[sc.pos+1] == '$' {
			flushPara()
			mathPos := base + sc.pos
			sc.pos += 2
			end := strings.Index(src[sc.pos:], "$$")
			var tex string
			if end >= 0 {
				tex = src[sc.pos : sc.pos+end]
				sc.pos += end + 2
			} else {
				tex = src[sc.pos:]
				sc.pos = len(src)
			}
			p.emitMathBlock(tex, "", "", mathPos, quote)
			continue
		}

		if ch == '\\' {
			// \[ ... \] display math
			if sc.pos+1 < len(src) && src[sc.pos+1] == '[' {
				flushPara()
				mathPos := base + sc.pos
				sc.pos += 2
				end := strings.Index(src[sc.pos:], `\]`)
				var tex string
				if end >= 0 {
					tex = src[sc.pos : sc.pos+end]
					sc.pos += end + 2
				} else {
					tex = src[sc.pos:]
					sc.pos = len(src)
				}
				p.emitMathBlock(tex, "", "", mathPos, quote)
				continue
			}

			savePos := sc.pos
			cmd := sc.readCommand()
			switch cmd {
			case "title":
				flushPara()
				sc.skipSpaces()
				sc.readOptArg()
				sc.skipSpaces()
				if v, ok := sc.readGroup(); ok {
					p.title, p.titlePos = v, base+savePos
				}
				continue
			case "author":
				flushPara()
				sc.skipSpaces()
				sc.readOptArg()
				sc.skipSpaces()
				if v, ok := sc.readGroup(); ok {
					p.author, p.authorPos = v, base+savePos
				}
				continue
			case "date":
				flushPara()
				sc.skipSpaces()
				if v, ok := sc.readGroup(); ok {
					p.date, p.datePos = v, base+savePos
				}
				continue
			case "maketitle":
				flushPara()
				p.emitMakeTitle()
				continue
			case "appendix":
				flushPara()
				p.inAppendix = true
				p.secNum[1], p.secNum[2], p.secNum[3] = 0, 0, 0
				continue
			case "part", "chapter", "section", "subsection", "subsubsection", "paragraph", "subparagraph":
				flushPara()
				starred := sc.skipStar()
				sc.skipSpaces()
				sc.readOptArg()
				sc.skipSpaces()
				title, _ := sc.readGroup()
				// Capture an immediately following \label{...} on the same or next line.
				var anchors []string
				sc.skipInlineSpaces()
				if sc.peekCmd("label") {
					sc.readCommand()
					sc.skipSpaces()
					if lbl, ok := sc.readGroup(); ok {
						if k := strings.TrimSpace(lbl); k != "" {
							anchors = append(anchors, labelAnchor(k))
						}
					}
				}
				p.emitSection(cmd, starred, title, anchors, base+savePos, quote)
				continue
			case "par":
				flushPara()
				continue
			case "hrule", "hrulefill":
				flushPara()
				p.blocks = append(p.blocks, markdownBlock{kind: markdownRule, quote: quote, line: p.lineOf(base + savePos)})
				continue
			case "vspace", "hspace", "vskip", "hskip":
				sc.skipStar()
				sc.skipSpaces()
				sc.readGroup()
				continue
			case "noindent", "indent", "smallskip", "medskip", "bigskip", "newpage", "clearpage", "cleardoublepage", "pagebreak", "tableofcontents", "listoffigures", "listoftables", "IEEEoverridecommandlockouts":
				if cmd == "newpage" || cmd == "clearpage" || cmd == "cleardoublepage" {
					flushPara()
				}
				continue
			case "centering":
				align = ui.Center
				continue
			case "color":
				sc.skipSpaces()
				if col, ok := sc.readGroup(); ok {
					st.tone = parseLatexColor(col)
				}
				continue
			case "label":
				sc.skipSpaces()
				if lbl, ok := sc.readGroup(); ok {
					if k := strings.TrimSpace(lbl); k != "" {
						anchor := labelAnchor(k)
						if paraBuf.Len() == 0 && len(p.blocks) > 0 {
							p.blocks[len(p.blocks)-1].anchors = append(p.blocks[len(p.blocks)-1].anchors, anchor)
						} else {
							p.pendingAnchors = append(p.pendingAnchors, anchor)
						}
					}
				}
				continue
			case "includegraphics":
				flushPara()
				sc.skipSpaces()
				sc.readOptArg()
				sc.skipSpaces()
				if imgPath, ok := sc.readGroup(); ok {
					p.emitImage(strings.TrimSpace(imgPath), base+savePos, quote, align)
				}
				continue
			case "centerline":
				flushPara()
				sc.skipSpaces()
				if inner, ok := sc.readGroup(); ok {
					p.parseBlocks(inner, base+savePos, quote, ui.Center, st)
				}
				continue
			case "begin":
				sc.skipSpaces()
				env, ok := sc.readGroup()
				if !ok {
					continue
				}
				env = strings.TrimSpace(env)
				// Inline math environment stays inside paragraph.
				if env == "math" {
					if paraPos < 0 {
						paraPos = base + savePos
					}
					content, _, _ := sc.readEnvironment(env)
					paraBuf.WriteByte('$')
					paraBuf.WriteString(content)
					paraBuf.WriteByte('$')
					continue
				}
				flushPara()
				envBodyStart := sc.pos
				content, _, found := sc.readEnvironment(env)
				if !found {
					continue
				}
				p.emitEnvironment(env, content, base+savePos, base+envBodyStart, quote, align, st)
				continue
			case "bibliographystyle", "bibliography", "documentclass", "usepackage":
				// Skip preamble commands if encountered in a fragment.
				sc.skipSpaces()
				sc.readOptArg()
				sc.skipSpaces()
				sc.readGroup()
				continue
			default:
				// Inline command: keep original text in paragraph buffer.
				if paraPos < 0 {
					paraPos = base + savePos
				}
				paraBuf.WriteString(src[savePos:sc.pos])
				// If it's \verb|...|, copy its delimited body verbatim so
				// blank lines or % inside \verb don't split the paragraph.
				if cmd == "verb" || cmd == "lstinline" {
					sc.skipStar()
					if sc.pos < len(src) {
						delim := src[sc.pos]
						vStart := sc.pos
						sc.pos++
						if end := strings.IndexByte(src[sc.pos:], delim); end >= 0 {
							sc.pos += end + 1
						} else {
							sc.pos = len(src)
						}
						paraBuf.WriteString(src[vStart:sc.pos])
					}
				}
				continue
			}
		}

		// Regular text character.
		if paraPos < 0 && ch != ' ' && ch != '\t' && ch != '\r' {
			paraPos = base + sc.pos
		}
		// Keep inline math $...$ intact inside paragraph buffer.
		if ch == '$' {
			start := sc.pos
			sc.pos++
			for sc.pos < len(src) {
				if src[sc.pos] == '\\' && sc.pos+1 < len(src) {
					sc.pos += 2
					continue
				}
				if src[sc.pos] == '$' {
					sc.pos++
					break
				}
				sc.pos++
			}
			paraBuf.WriteString(src[start:sc.pos])
			continue
		}
		paraBuf.WriteByte(ch)
		sc.pos++
	}

	flushPara()
}

func (p *latexParser) emitMakeTitle() {
	if p.title != "" {
		// Split title on \\ so subtitles render cleanly below the H1 heading.
		parts := splitLatexRows(p.title)
		mainRuns := p.parseInline(strings.TrimSpace(parts[0]), p.titlePos, latexStyle{})
		if len(mainRuns) > 0 {
			p.blocks = append(p.blocks, markdownBlock{
				kind:    markdownHeading,
				level:   1,
				runs:    markdownMerge(mainRuns),
				align:   ui.Center,
				slug:    markdownSlug(markdownRunsText(mainRuns)),
				anchors: p.takePendingAnchors(nil),
				line:    p.lineOf(p.titlePos),
			})
		}
		for _, sub := range parts[1:] {
			sub = strings.TrimSpace(sub)
			if sub == "" {
				continue
			}
			subRuns := p.parseInline(sub, p.titlePos, latexStyle{small: true})
			if len(subRuns) > 0 {
				p.blocks = append(p.blocks, markdownBlock{
					kind:    markdownParagraph,
					runs:    markdownMerge(subRuns),
					align:   ui.Center,
					tight:   true,
					anchors: p.takePendingAnchors(nil),
					line:    p.lineOf(p.titlePos),
				})
			}
		}
	}
	if p.author != "" {
		p.emitAuthors(p.author, p.authorPos)
	}
	if p.date != "" {
		dateRuns := p.parseInline(p.date, p.datePos, latexStyle{small: true, tone: toneMuted})
		if len(dateRuns) > 0 {
			p.blocks = append(p.blocks, markdownBlock{
				kind:    markdownParagraph,
				runs:    markdownMerge(dateRuns),
				align:   ui.Center,
				anchors: p.takePendingAnchors(nil),
				line:    p.lineOf(p.datePos),
			})
		}
	}
}

func (p *latexParser) emitAuthors(authorSrc string, pos int) {
	// Split authors by \and.
	authors := splitLatexCommand(authorSrc, "and")
	line := p.lineOf(pos)
	for i, auth := range authors {
		auth = strings.TrimSpace(auth)
		if auth == "" {
			continue
		}
		runs := p.parseAuthorBlock(auth, pos)
		if len(runs) == 0 {
			continue
		}
		p.blocks = append(p.blocks, markdownBlock{
			kind:  markdownParagraph,
			runs:  markdownMerge(runs),
			align: ui.Center,
			tight: i < len(authors)-1,
			line:  line,
		})
	}
}

func (p *latexParser) parseAuthorBlock(src string, pos int) []markdownInline {
	// Handle \IEEEauthorblockN{name} and \IEEEauthorblockA{affil} cleanly.
	sc := texScanner{s: src}
	var runs []markdownInline
	var plain strings.Builder
	flushPlain := func() {
		if s := strings.TrimSpace(plain.String()); s != "" {
			runs = append(runs, p.parseInline(s, pos, latexStyle{})...)
		}
		plain.Reset()
	}
	for sc.pos < len(src) {
		if src[sc.pos] == '%' {
			sc.skipComment()
			continue
		}
		if src[sc.pos] == '\\' {
			save := sc.pos
			cmd := sc.readCommand()
			switch cmd {
			case "IEEEauthorblockN":
				flushPlain()
				sc.skipSpaces()
				if name, ok := sc.readGroup(); ok {
					if len(runs) > 0 {
						runs = append(runs, markdownInline{text: "\n"})
					}
					runs = append(runs, p.parseInline(name, pos, latexStyle{bold: true})...)
				}
				continue
			case "IEEEauthorblockA", "affiliation":
				flushPlain()
				sc.skipSpaces()
				if aff, ok := sc.readGroup(); ok {
					// Collapse \\ inside affiliation to ", " for a compact readable line.
					parts := splitLatexRows(aff)
					var cleaned []string
					for _, part := range parts {
						if s := strings.TrimSpace(part); s != "" {
							cleaned = append(cleaned, s)
						}
					}
					if len(cleaned) > 0 {
						if len(runs) > 0 {
							runs = append(runs, markdownInline{text: "\n"})
						}
						runs = append(runs, p.parseInline(strings.Join(cleaned, ", "), pos, latexStyle{small: true, tone: toneMuted})...)
					}
				}
				continue
			case "email":
				flushPlain()
				sc.skipSpaces()
				if em, ok := sc.readGroup(); ok {
					if len(runs) > 0 {
						runs = append(runs, markdownInline{text: " · "})
					}
					runs = append(runs, markdownInline{text: strings.TrimSpace(em), code: true, small: true})
				}
				continue
			default:
				plain.WriteString(src[save:sc.pos])
				continue
			}
		}
		plain.WriteByte(src[sc.pos])
		sc.pos++
	}
	flushPlain()
	return runs
}

func (p *latexParser) emitSection(cmd string, starred bool, title string, anchors []string, pos int, quote int) {
	var level int
	var num string
	switch cmd {
	case "part", "chapter":
		level = 1
		if !starred {
			p.secNum[0]++
			p.secNum[1], p.secNum[2], p.secNum[3] = 0, 0, 0
			num = strconv.Itoa(p.secNum[0])
		}
	case "section":
		level = 2
		if !starred {
			p.secNum[1]++
			p.secNum[2], p.secNum[3] = 0, 0
			num = formatSectionNum(p.secNum, 1, p.inAppendix)
		}
	case "subsection":
		level = 3
		if !starred {
			p.secNum[2]++
			p.secNum[3] = 0
			num = formatSectionNum(p.secNum, 2, p.inAppendix)
		}
	case "subsubsection":
		level = 4
		if !starred {
			p.secNum[3]++
			num = formatSectionNum(p.secNum, 3, p.inAppendix)
		}
	case "paragraph":
		level = 5
	case "subparagraph":
		level = 6
	}

	runs := p.parseInline(title, pos, latexStyle{})
	if num != "" {
		runs = append([]markdownInline{{text: num + " "}}, runs...)
	}
	if len(runs) == 0 {
		runs = []markdownInline{{text: title}}
	}
	anchors = p.takePendingAnchors(anchors)
	p.blocks = append(p.blocks, markdownBlock{
		kind:    markdownHeading,
		level:   level,
		runs:    markdownMerge(runs),
		quote:   quote,
		slug:    markdownSlug(markdownRunsText(runs)),
		anchors: anchors,
		line:    p.lineOf(pos),
	})
}

func (p *latexParser) emitParagraph(raw string, pos int, quote int, align ui.Align, st latexStyle) {
	runs := p.parseInline(raw, pos, st)
	runs = trimInlineSpace(runs)
	if len(runs) == 0 {
		return
	}
	p.blocks = append(p.blocks, markdownBlock{
		kind:    markdownParagraph,
		runs:    markdownMerge(runs),
		quote:   quote,
		align:   align,
		anchors: p.takePendingAnchors(nil),
		line:    p.lineOf(pos),
	})
}

func (p *latexParser) emitMathBlock(tex, wrapEnv, eqNum string, pos int, quote int) {
	labels := extractLabels(tex)
	clean := strings.TrimSpace(labelRe.ReplaceAllString(tex, ""))
	clean = strings.ReplaceAll(clean, `\nonumber`, "")
	clean = strings.ReplaceAll(clean, `\notag`, "")
	clean = strings.TrimSpace(clean)
	if clean == "" {
		return
	}
	if wrapEnv != "" {
		clean = `\begin{` + wrapEnv + "}\n" + clean + "\n" + `\end{` + wrapEnv + `}`
	}
	anchors := p.takePendingAnchors(nil)
	for _, k := range labels {
		anchors = append(anchors, labelAnchor(k))
	}
	eqLabel := ""
	if eqNum != "" {
		eqLabel = "(" + eqNum + ")"
	}
	p.blocks = append(p.blocks, markdownBlock{
		kind:     markdownMathBlock,
		runs:     []markdownInline{{text: clean, code: true}},
		formula:  p.formula(clean, true),
		equation: eqLabel,
		quote:    quote,
		anchors:  anchors,
		line:     p.lineOf(pos),
	})
}

func (p *latexParser) emitImage(dest string, pos int, quote int, align ui.Align) {
	img := p.loadPicture(dest)
	kind := markdownImageBlock
	if img.bitmap == nil {
		kind = markdownParagraph
	}
	p.blocks = append(p.blocks, markdownBlock{
		kind:    kind,
		runs:    []markdownInline{img},
		quote:   quote,
		align:   align,
		anchors: p.takePendingAnchors(nil),
		line:    p.lineOf(pos),
	})
}

func (p *latexParser) emitAlertEnv(alert markdownAlert, title, content string, envPos, bodyPos, quote int, align ui.Align, st latexStyle, anchors []string) int {
	q := quote + 1
	p.blocks = append(p.blocks, markdownBlock{
		kind:    markdownAlertTitle,
		quote:   q,
		alert:   alert,
		alertAt: q,
		title:   title,
		anchors: anchors,
		line:    p.lineOf(envPos),
	})
	startLen := len(p.blocks)
	p.parseBlocks(content, bodyPos, q, align, st)
	for i := startLen; i < len(p.blocks); i++ {
		p.blocks[i].alert = alert
		p.blocks[i].alertAt = q
	}
	return startLen
}

func (p *latexParser) emitEnvironment(env, content string, envPos, bodyPos int, quote int, align ui.Align, st latexStyle) {
	line := p.lineOf(envPos)
	switch env {
	case "abstract":
		p.emitAlertEnv(alertAbstract, "Abstract", content, envPos, bodyPos, quote, align, st, nil)

	case "IEEEkeywords", "keywords":
		title := "Keywords — "
		if env == "IEEEkeywords" {
			title = "Index Terms — "
		}
		runs := append([]markdownInline{{text: title, bold: true, italic: true}}, p.parseInline(strings.TrimSpace(content), bodyPos, latexStyle{italic: true})...)
		p.blocks = append(p.blocks, markdownBlock{
			kind:  markdownParagraph,
			runs:  markdownMerge(runs),
			quote: quote,
			align: align,
			line:  line,
		})

	case "quote", "quotation":
		p.parseBlocks(content, bodyPos, quote+1, align, st)

	case "center":
		p.parseBlocks(content, bodyPos, quote, ui.Center, st)

	case "flushleft":
		p.parseBlocks(content, bodyPos, quote, ui.Start, st)

	case "flushright":
		p.parseBlocks(content, bodyPos, quote, ui.End, st)

	case "itemize", "enumerate", "description":
		p.emitList(env, content, bodyPos, 1, quote, st)

	case "equation", "equation*", "displaymath":
		eqNum := ""
		if env == "equation" {
			p.eqNum++
			eqNum = strconv.Itoa(p.eqNum)
		}
		p.emitMathBlock(content, "", eqNum, envPos, quote)

	case "align", "align*", "eqnarray", "eqnarray*":
		eqNum := ""
		if !strings.HasSuffix(env, "*") {
			p.eqNum++
			eqNum = strconv.Itoa(p.eqNum)
		}
		p.emitMathBlock(content, "aligned", eqNum, envPos, quote)

	case "gather", "gather*", "multline", "multline*":
		eqNum := ""
		if !strings.HasSuffix(env, "*") {
			p.eqNum++
			eqNum = strconv.Itoa(p.eqNum)
		}
		p.emitMathBlock(content, "gathered", eqNum, envPos, quote)

	case "subequations":
		p.parseBlocks(content, bodyPos, quote, align, st)

	case "figure", "figure*":
		p.emitFigure(content, envPos, bodyPos, quote, st)

	case "table", "table*":
		p.emitTableFloat(content, envPos, bodyPos, quote, st)

	case "tabular", "tabular*", "tabularx", "longtable":
		p.emitTabular(env, content, envPos, quote, nil)

	case "verbatim", "lstlisting", "minted", "algorithmic", "algorithm", "alltt":
		p.emitCodeEnv(env, content, envPos, quote)

	case "thebibliography":
		p.emitBibliography(content, envPos, bodyPos, quote)

	case "proof":
		startLen := p.emitAlertEnv(alertNote, "Proof", content, envPos, bodyPos, quote, align, st, nil)
		if len(p.blocks) > startLen && p.blocks[len(p.blocks)-1].kind == markdownParagraph {
			last := &p.blocks[len(p.blocks)-1]
			last.runs = append(last.runs, markdownInline{text: " □"})
		}

	default:
		if isTheoremEnv(env) {
			p.emitTheorem(env, content, envPos, bodyPos, quote, align, st)
			return
		}
		// Unknown environment: render its body so prose is never lost.
		p.parseBlocks(content, bodyPos, quote, align, st)
	}
}

func (p *latexParser) emitTheorem(env, content string, envPos, bodyPos int, quote int, align ui.Align, st latexStyle) {
	baseName := strings.TrimSuffix(env, "*")
	title := strings.ToUpper(baseName[:1]) + baseName[1:]
	if !strings.HasSuffix(env, "*") {
		p.thmNums[env]++
		title = fmt.Sprintf("%s %d", title, p.thmNums[env])
	}
	sc := texScanner{s: content}
	sc.skipSpaces()
	if opt, ok := sc.readOptArg(); ok && strings.TrimSpace(opt) != "" {
		title += " (" + strings.TrimSpace(opt) + ")"
		content = content[sc.pos:]
		bodyPos += sc.pos
	}
	var anchors []string
	for _, k := range extractLabels(content) {
		anchors = append(anchors, labelAnchor(k))
	}
	alert := alertInfo
	switch baseName {
	case "definition":
		alert = alertAbstract
	case "example":
		alert = alertExample
	case "remark", "note":
		alert = alertNote
	}
	p.emitAlertEnv(alert, title, content, envPos, bodyPos, quote, align, st, anchors)
}

func (p *latexParser) emitList(env, content string, bodyPos int, depth int, quote int, st latexStyle) {
	// Skip optional list options like \begin{enumerate}[label=(\alph*)]
	sc := texScanner{s: content}
	sc.skipInlineSpaces()
	sc.readOptArg()
	items := splitLatexItems(content[sc.pos:])
	itemBase := bodyPos + sc.pos

	for idx, it := range items {
		marker := "•"
		markerW := float32(1.2)
		var leadRuns []markdownInline
		switch env {
		case "enumerate":
			if it.opt != "" {
				marker = it.opt
			} else {
				marker = strconv.Itoa(idx+1) + "."
			}
			markerW = max(1.5, float32(len(marker))*0.65)
		case "itemize":
			if it.opt != "" {
				marker = it.opt
				markerW = max(1.2, float32(len(marker))*0.65)
			}
		case "description":
			marker = "•"
			if it.opt != "" {
				leadRuns = p.parseInline(it.opt, itemBase+it.pos, latexStyle{bold: true})
				leadRuns = append(leadRuns, markdownInline{text: " — "})
			}
		}

		// Parse item text, supporting nested itemize/enumerate/description.
		p.emitListItem(it.body, itemBase+it.pos, depth, quote, marker, markerW, leadRuns, st)
	}
}

type latexListItem struct {
	opt  string
	body string
	pos  int
}

func splitLatexItems(src string) []latexListItem {
	var items []latexListItem
	sc := texScanner{s: src}
	envDepth := 0
	curStart := -1
	curOpt := ""

	for sc.pos < len(src) {
		if src[sc.pos] == '%' {
			sc.skipComment()
			continue
		}
		if src[sc.pos] == '\\' {
			cmdPos := sc.pos
			cmd := sc.readCommand()
			switch cmd {
			case "begin":
				sc.skipSpaces()
				sc.readGroup()
				envDepth++
			case "end":
				sc.skipSpaces()
				sc.readGroup()
				if envDepth > 0 {
					envDepth--
				}
			case "item":
				if envDepth == 0 {
					if curStart >= 0 {
						items = append(items, latexListItem{
							opt:  curOpt,
							body: strings.TrimSpace(src[curStart:cmdPos]),
							pos:  curStart,
						})
					}
					sc.skipInlineSpaces()
					opt, _ := sc.readOptArg()
					curOpt = strings.TrimSpace(opt)
					curStart = sc.pos
				}
			}
			continue
		}
		sc.pos++
	}
	if curStart >= 0 {
		items = append(items, latexListItem{
			opt:  curOpt,
			body: strings.TrimSpace(src[curStart:]),
			pos:  curStart,
		})
	}
	return items
}

func (p *latexParser) emitListItem(body string, pos int, depth int, quote int, marker string, markerW float32, lead []markdownInline, st latexStyle) {
	offset := float32(depth-1) * 1.5
	sc := texScanner{s: body}
	var textBuf strings.Builder
	firstBlock := true

	flushText := func() {
		raw := strings.TrimSpace(textBuf.String())
		textBuf.Reset()
		if raw == "" && len(lead) == 0 {
			return
		}
		runs := p.parseInline(raw, pos, st)
		runs = trimInlineSpace(runs)
		if firstBlock && len(lead) > 0 {
			runs = append(lead, runs...)
			lead = nil
		}
		if len(runs) == 0 {
			return
		}
		b := markdownBlock{
			kind:   markdownParagraph,
			runs:   markdownMerge(runs),
			indent: depth,
			offset: offset,
			quote:  quote,
			tight:  true,
			line:   p.lineOf(pos),
		}
		if firstBlock {
			b.marker = marker
			b.markerWidth = markerW
			firstBlock = false
		} else {
			b.offset += markerW + 0.5
		}
		p.blocks = append(p.blocks, b)
	}

	for sc.pos < len(body) {
		if body[sc.pos] == '%' {
			sc.skipComment()
			continue
		}
		if body[sc.pos] == '\\' {
			save := sc.pos
			cmd := sc.readCommand()
			if cmd == "begin" {
				sc.skipSpaces()
				if env, ok := sc.readGroup(); ok {
					env = strings.TrimSpace(env)
					if env == "itemize" || env == "enumerate" || env == "description" {
						flushText()
						innerStart := sc.pos
						if inner, _, found := sc.readEnvironment(env); found {
							p.emitList(env, inner, pos+innerStart, depth+1, quote, st)
							continue
						}
					}
				}
			}
			textBuf.WriteString(body[save:sc.pos])
			continue
		}
		textBuf.WriteByte(body[sc.pos])
		sc.pos++
	}
	flushText()
}

func (p *latexParser) emitFigure(content string, envPos, bodyPos int, quote int, st latexStyle) {
	// Skip optional placement [htbp]
	sc := texScanner{s: content}
	sc.skipInlineSpaces()
	sc.readOptArg()
	rest := content[sc.pos:]
	restBase := bodyPos + sc.pos

	p.figNum++
	num := strconv.Itoa(p.figNum)
	labels := extractLabels(rest)
	var anchors []string
	for _, k := range labels {
		anchors = append(anchors, labelAnchor(k))
	}

	// Extract \caption{...} and \includegraphics{...}
	var caption string
	var captionPos int
	var images []struct {
		dest string
		pos  int
	}
	fsc := texScanner{s: rest}
	for fsc.pos < len(rest) {
		if rest[fsc.pos] == '%' {
			fsc.skipComment()
			continue
		}
		if rest[fsc.pos] == '\\' {
			cPos := fsc.pos
			cmd := fsc.readCommand()
			switch cmd {
			case "includegraphics":
				fsc.skipSpaces()
				fsc.readOptArg()
				fsc.skipSpaces()
				if dest, ok := fsc.readGroup(); ok {
					images = append(images, struct {
						dest string
						pos  int
					}{strings.TrimSpace(dest), restBase + cPos})
				}
			case "caption":
				fsc.skipSpaces()
				fsc.readOptArg()
				fsc.skipSpaces()
				if capText, ok := fsc.readGroup(); ok {
					caption, captionPos = capText, restBase+cPos
				}
			}
			continue
		}
		fsc.pos++
	}

	firstAnchorAttached := false
	for _, im := range images {
		img := p.loadPicture(im.dest)
		var bAnchors []string
		if !firstAnchorAttached {
			bAnchors = anchors
			firstAnchorAttached = true
		}
		kind := markdownImageBlock
		if img.bitmap == nil {
			kind = markdownParagraph
		}
		p.blocks = append(p.blocks, markdownBlock{
			kind:    kind,
			runs:    []markdownInline{img},
			quote:   quote,
			align:   ui.Center,
			anchors: bAnchors,
			line:    p.lineOf(im.pos),
		})
	}

	if caption != "" {
		runs := append([]markdownInline{{text: "Fig. " + num + ": ", bold: true}}, p.parseInline(caption, captionPos, latexStyle{small: true})...)
		var bAnchors []string
		if !firstAnchorAttached {
			bAnchors = anchors
		}
		p.blocks = append(p.blocks, markdownBlock{
			kind:    markdownParagraph,
			runs:    markdownMerge(runs),
			quote:   quote,
			align:   ui.Center,
			anchors: bAnchors,
			line:    p.lineOf(captionPos),
		})
	} else if len(images) == 0 {
		// Fallback: render figure body as blocks.
		p.parseBlocks(rest, restBase, quote, ui.Center, st)
	}
}

func (p *latexParser) emitTableFloat(content string, envPos, bodyPos int, quote int, st latexStyle) {
	sc := texScanner{s: content}
	sc.skipInlineSpaces()
	sc.readOptArg()
	rest := content[sc.pos:]
	restBase := bodyPos + sc.pos

	p.tabNum++
	num := strconv.Itoa(p.tabNum)
	labels := extractLabels(rest)
	var anchors []string
	for _, k := range labels {
		anchors = append(anchors, labelAnchor(k))
	}

	// Find caption and tabular environment(s).
	var caption string
	var captionPos int
	type tabPart struct {
		env     string
		content string
		pos     int
	}
	var tabulars []tabPart

	tsc := texScanner{s: rest}
	for tsc.pos < len(rest) {
		if rest[tsc.pos] == '%' {
			tsc.skipComment()
			continue
		}
		if rest[tsc.pos] == '\\' {
			cPos := tsc.pos
			cmd := tsc.readCommand()
			switch cmd {
			case "caption":
				tsc.skipSpaces()
				tsc.readOptArg()
				tsc.skipSpaces()
				if capText, ok := tsc.readGroup(); ok {
					caption, captionPos = capText, restBase+cPos
				}
			case "begin":
				tsc.skipSpaces()
				if env, ok := tsc.readGroup(); ok {
					env = strings.TrimSpace(env)
					if env == "tabular" || env == "tabular*" || env == "tabularx" || env == "longtable" {
						innerStart := tsc.pos
						if inner, _, found := tsc.readEnvironment(env); found {
							tabulars = append(tabulars, tabPart{env: env, content: inner, pos: restBase + innerStart})
						}
					}
				}
			}
			continue
		}
		tsc.pos++
	}

	firstAnchorAttached := false
	if caption != "" {
		runs := append([]markdownInline{{text: "Table " + num + ": ", bold: true}}, p.parseInline(caption, captionPos, latexStyle{small: true})...)
		p.blocks = append(p.blocks, markdownBlock{
			kind:    markdownParagraph,
			runs:    markdownMerge(runs),
			quote:   quote,
			align:   ui.Center,
			anchors: anchors,
			tight:   true,
			line:    p.lineOf(captionPos),
		})
		firstAnchorAttached = true
	}

	for _, tb := range tabulars {
		var bAnchors []string
		if !firstAnchorAttached {
			bAnchors = anchors
			firstAnchorAttached = true
		}
		p.emitTabular(tb.env, tb.content, tb.pos, quote, bAnchors)
	}

	if len(tabulars) == 0 && caption == "" {
		p.parseBlocks(rest, restBase, quote, ui.Center, st)
	}
}

func (p *latexParser) emitTabular(env, content string, pos int, quote int, anchors []string) {
	sc := texScanner{s: content}
	sc.skipSpaces()
	// tabular* and tabularx take a width argument before the column spec.
	if env == "tabular*" || env == "tabularx" {
		sc.readGroup()
		sc.skipSpaces()
	}
	// Optional vertical alignment [t], [b], [c].
	sc.readOptArg()
	sc.skipSpaces()
	colSpec, _ := sc.readGroup()
	colAligns := parseTabularAligns(colSpec)
	body := content[sc.pos:]

	rawRows := splitLatexRows(body)
	type parsedCell struct {
		runs  []markdownInline
		align east.Alignment
		span  int
	}
	type parsedRow struct {
		cells []parsedCell
	}

	var rows []parsedRow
	seenHlineAfterFirst := false
	headerEndIdx := -1

	for _, rr := range rawRows {
		hadLeadingRule := false
		trimmed := strings.TrimSpace(rr)
		// Strip leading \hline, \cline{...}, \toprule, \midrule, \bottomrule.
		for {
			rest, stripped := stripLeadingTableRule(trimmed)
			if !stripped {
				break
			}
			hadLeadingRule = true
			trimmed = strings.TrimSpace(rest)
		}
		if hadLeadingRule && len(rows) > 0 && !seenHlineAfterFirst {
			// A horizontal rule after the initial row(s) marks the end of the header.
			seenHlineAfterFirst = true
			headerEndIdx = len(rows)
		}
		if trimmed == "" {
			continue
		}
		// Strip trailing table rules on the last row (when no trailing \\).
		for {
			rest, stripped := stripTrailingTableRule(trimmed)
			if !stripped {
				break
			}
			trimmed = strings.TrimSpace(rest)
		}
		if trimmed == "" {
			continue
		}

		rawCells := splitLatexCells(trimmed)
		var cells []parsedCell
		colIdx := 0
		for _, rc := range rawCells {
			rc = strings.TrimSpace(rc)
			span := 1
			al := east.AlignNone
			if colIdx < len(colAligns) {
				al = colAligns[colIdx]
			}
			// Check \multicolumn{n}{spec}{content}
			if n, spec, inner, ok := parseMulticolumn(rc); ok {
				span = max(1, n)
				if mcAligns := parseTabularAligns(spec); len(mcAligns) > 0 {
					al = mcAligns[0]
				}
				rc = inner
			}
			// Check \multirow{n}{width}{content}
			if inner, ok := parseMultirow(rc); ok {
				rc = inner
			}
			runs := markdownMerge(trimInlineSpace(p.parseInline(rc, pos, latexStyle{})))
			cells = append(cells, parsedCell{runs: runs, align: al, span: span})
			colIdx += span
		}
		if len(cells) > 0 {
			rows = append(rows, parsedRow{cells: cells})
		}
	}

	if len(rows) == 0 {
		return
	}
	if headerEndIdx <= 0 {
		headerEndIdx = 1
	}
	// If every row was before the rule (e.g. only 1 row), treat only row 0 as header.
	if headerEndIdx >= len(rows) && len(rows) > 1 {
		headerEndIdx = 1
	}

	firstBlock := len(p.blocks)
	bodyRow := 0
	for i, r := range rows {
		kind := markdownTable
		rowNum := 0
		if i < headerEndIdx {
			kind = markdownTableHeader
		} else {
			bodyRow++
			rowNum = bodyRow
		}
		cellRuns := make([][]markdownInline, len(r.cells))
		aligns := make([]east.Alignment, len(r.cells))
		spans := make([]int, len(r.cells))
		hasSpan := false
		for k, cell := range r.cells {
			cellRuns[k] = cell.runs
			aligns[k] = cell.align
			spans[k] = cell.span
			if cell.span > 1 {
				hasSpan = true
			}
		}
		b := markdownBlock{
			kind:   kind,
			cells:  cellRuns,
			aligns: aligns,
			table:  firstBlock,
			row:    rowNum,
			last:   i == len(rows)-1,
			quote:  quote,
			line:   p.lineOf(pos),
		}
		if hasSpan {
			b.colSpans = spans
		}
		if i == 0 && len(anchors) > 0 {
			b.anchors = anchors
		}
		p.blocks = append(p.blocks, b)
	}
}

func parseTabularAligns(spec string) []east.Alignment {
	var out []east.Alignment
	sc := texScanner{s: spec}
	for sc.pos < len(spec) {
		ch := spec[sc.pos]
		sc.pos++
		switch ch {
		case 'l', 'L', 'X':
			out = append(out, east.AlignLeft)
		case 'c', 'C':
			out = append(out, east.AlignCenter)
		case 'r', 'R':
			out = append(out, east.AlignRight)
		case 'p', 'm', 'b':
			sc.readGroup()
			out = append(out, east.AlignLeft)
		case '@', '!':
			sc.readGroup()
		case '*':
			nStr, ok1 := sc.readGroup()
			sub, ok2 := sc.readGroup()
			if ok1 && ok2 {
				if n, err := strconv.Atoi(strings.TrimSpace(nStr)); err == nil && n > 0 && n <= 64 {
					subAligns := parseTabularAligns(sub)
					for range n {
						out = append(out, subAligns...)
					}
				}
			}
		}
	}
	return out
}

func stripLeadingTableRule(s string) (string, bool) {
	if !strings.HasPrefix(s, `\`) {
		return s, false
	}
	sc := texScanner{s: s}
	cmd := sc.readCommand()
	switch cmd {
	case "hline", "toprule", "midrule", "bottomrule":
		return s[sc.pos:], true
	case "cline", "cmidrule":
		sc.skipInlineSpaces()
		sc.readOptArg()
		sc.skipInlineSpaces()
		sc.readGroup()
		return s[sc.pos:], true
	}
	return s, false
}

func stripTrailingTableRule(s string) (string, bool) {
	for _, rule := range []string{`\hline`, `\bottomrule`, `\midrule`, `\toprule`} {
		if strings.HasSuffix(s, rule) {
			return strings.TrimSuffix(s, rule), true
		}
	}
	return s, false
}

func parseMulticolumn(s string) (n int, spec, content string, ok bool) {
	if !strings.HasPrefix(s, `\multicolumn`) {
		return 0, "", "", false
	}
	sc := texScanner{s: s}
	if sc.readCommand() != "multicolumn" {
		return 0, "", "", false
	}
	sc.skipSpaces()
	nStr, ok1 := sc.readGroup()
	sc.skipSpaces()
	spec, ok2 := sc.readGroup()
	sc.skipSpaces()
	content, ok3 := sc.readGroup()
	if !ok1 || !ok2 || !ok3 {
		return 0, "", "", false
	}
	n, err := strconv.Atoi(strings.TrimSpace(nStr))
	if err != nil || n < 1 {
		return 0, "", "", false
	}
	return n, spec, content, true
}

func parseMultirow(s string) (content string, ok bool) {
	if !strings.HasPrefix(s, `\multirow`) {
		return "", false
	}
	sc := texScanner{s: s}
	if sc.readCommand() != "multirow" {
		return "", false
	}
	sc.skipSpaces()
	if _, ok1 := sc.readGroup(); !ok1 {
		return "", false
	}
	sc.skipSpaces()
	if _, ok2 := sc.readGroup(); !ok2 {
		return "", false
	}
	sc.skipSpaces()
	content, ok3 := sc.readGroup()
	return content, ok3
}

func (p *latexParser) emitCodeEnv(env, content string, pos int, quote int) {
	lang := ""
	sc := texScanner{s: content}
	sc.skipInlineSpaces()
	switch env {
	case "minted":
		if _, ok := sc.readOptArg(); ok {
			sc.skipInlineSpaces()
		}
		if g, ok := sc.readGroup(); ok {
			lang = strings.TrimSpace(g)
		}
	case "lstlisting":
		if opt, ok := sc.readOptArg(); ok {
			for part := range strings.SplitSeq(opt, ",") {
				if k, v, found := strings.Cut(part, "="); found && strings.TrimSpace(k) == "language" {
					lang = strings.TrimSpace(v)
				}
			}
		}
	case "algorithmic", "algorithm":
		lang = "algorithm"
	}
	code := strings.Trim(content[sc.pos:], "\r\n")
	key := [2]string{lang, code}
	p.usedCode[key] = true
	runs, ok := p.cache.code[key]
	if !ok {
		runs = markdownCode(code, lang)
		runs = runs[:len(runs):len(runs)]
		p.cache.code[key] = runs
	}
	p.blocks = append(p.blocks, markdownBlock{
		kind:     markdownCodeBlock,
		language: lang,
		runs:     runs,
		quote:    quote,
		line:     p.lineOf(pos),
	})
}

func (p *latexParser) emitBibliography(content string, envPos, bodyPos int, quote int) {
	sc := texScanner{s: content}
	sc.skipSpaces()
	// Skip the width prototype argument, e.g. \begin{thebibliography}{00}
	sc.readGroup()
	rest := content[sc.pos:]
	restBase := bodyPos + sc.pos

	// If not preceded by a References heading, add one.
	needHead := true
	if len(p.blocks) > 0 {
		last := p.blocks[len(p.blocks)-1]
		if last.kind == markdownHeading && strings.Contains(strings.ToLower(markdownRunsText(last.runs)), "reference") {
			needHead = false
		}
	}
	if needHead {
		p.blocks = append(p.blocks, markdownBlock{
			kind:  markdownHeading,
			level: 2,
			runs:  []markdownInline{{text: "References"}},
			quote: quote,
			slug:  "references",
			line:  p.lineOf(envPos),
		})
	}

	// Split by \bibitem
	type bibEntry struct {
		key  string
		opt  string
		body string
		pos  int
	}
	var entries []bibEntry
	bsc := texScanner{s: rest}
	curKey, curOpt := "", ""
	curStart := -1
	for bsc.pos < len(rest) {
		if rest[bsc.pos] == '%' {
			bsc.skipComment()
			continue
		}
		if rest[bsc.pos] == '\\' {
			cmdPos := bsc.pos
			cmd := bsc.readCommand()
			if cmd == "bibitem" {
				if curStart >= 0 {
					entries = append(entries, bibEntry{
						key:  curKey,
						opt:  curOpt,
						body: strings.TrimSpace(rest[curStart:cmdPos]),
						pos:  curStart,
					})
				}
				bsc.skipSpaces()
				opt, _ := bsc.readOptArg()
				bsc.skipSpaces()
				key, _ := bsc.readGroup()
				curKey = strings.TrimSpace(key)
				curOpt = strings.TrimSpace(opt)
				curStart = bsc.pos
				continue
			}
		}
		bsc.pos++
	}
	if curStart >= 0 {
		entries = append(entries, bibEntry{
			key:  curKey,
			opt:  curOpt,
			body: strings.TrimSpace(rest[curStart:]),
			pos:  curStart,
		})
	}

	for _, e := range entries {
		p.bibNum++
		lbl := strconv.Itoa(p.bibNum)
		if e.opt != "" {
			lbl = e.opt
		}
		if ci, ok := p.cites[e.key]; ok && ci.label != "" {
			lbl = ci.label
		}
		marker := "[" + lbl + "]"
		runs := markdownMerge(trimInlineSpace(p.parseInline(e.body, restBase+e.pos, latexStyle{})))
		var anchors []string
		if e.key != "" {
			anchors = append(anchors, citeAnchor(e.key))
		}
		p.blocks = append(p.blocks, markdownBlock{
			kind:        markdownParagraph,
			runs:        runs,
			marker:      marker,
			markerWidth: max(1.8, float32(len(marker))*0.65),
			tight:       true,
			quote:       quote,
			anchors:     anchors,
			line:        p.lineOf(restBase + e.pos),
		})
	}
}

// parseInline converts inline LaTeX text into styled markdownInline runs.
func (p *latexParser) parseInline(src string, base int, st latexStyle) []markdownInline {
	var runs []markdownInline
	var buf strings.Builder
	sc := texScanner{s: src}

	flush := func() {
		if buf.Len() == 0 {
			return
		}
		runs = append(runs, makeInline(buf.String(), st))
		buf.Reset()
	}

	for sc.pos < len(src) {
		ch := src[sc.pos]

		// Comments inside inline text.
		if ch == '%' {
			sc.skipComment()
			continue
		}

		// Collapse whitespace runs to a single space.
		if ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n' {
			for sc.pos < len(src) && (src[sc.pos] == ' ' || src[sc.pos] == '\t' || src[sc.pos] == '\r' || src[sc.pos] == '\n') {
				sc.pos++
			}
			buf.WriteByte(' ')
			continue
		}

		// Non-breaking space ~
		if ch == '~' {
			buf.WriteRune('\u00a0')
			sc.pos++
			continue
		}

		// Typographic quotes: `` -> “, '' -> ”, ` -> ‘, ' -> ’
		if ch == '`' {
			if sc.pos+1 < len(src) && src[sc.pos+1] == '`' {
				buf.WriteRune('“')
				sc.pos += 2
			} else {
				buf.WriteRune('‘')
				sc.pos++
			}
			continue
		}
		if ch == '\'' {
			if sc.pos+1 < len(src) && src[sc.pos+1] == '\'' {
				buf.WriteRune('”')
				sc.pos += 2
			} else {
				buf.WriteRune('’')
				sc.pos++
			}
			continue
		}

		// Typographic dashes: --- -> —, -- -> –
		if ch == '-' {
			if strings.HasPrefix(src[sc.pos:], "---") {
				buf.WriteRune('—')
				sc.pos += 3
				continue
			}
			if strings.HasPrefix(src[sc.pos:], "--") {
				buf.WriteRune('–')
				sc.pos += 2
				continue
			}
		}

		// Bare URLs: https://... or http://...
		if (ch == 'h') && (strings.HasPrefix(src[sc.pos:], "https://") || strings.HasPrefix(src[sc.pos:], "http://")) {
			end := sc.pos
			for end < len(src) && !isURLStop(src[end]) {
				end++
			}
			// Trim trailing sentence punctuation.
			for end > sc.pos && strings.ContainsRune(".,;:!?)>", rune(src[end-1])) {
				end--
			}
			if end > sc.pos+8 {
				u := src[sc.pos:end]
				flush()
				r := makeInline(u, st)
				r.link = u
				runs = append(runs, r)
				sc.pos = end
				continue
			}
		}

		// Inline math $...$
		if ch == '$' {
			flush()
			sc.pos++
			mStart := sc.pos
			for sc.pos < len(src) {
				if src[sc.pos] == '\\' && sc.pos+1 < len(src) {
					sc.pos += 2
					continue
				}
				if src[sc.pos] == '$' {
					break
				}
				sc.pos++
			}
			tex := strings.TrimSpace(src[mStart:sc.pos])
			if sc.pos < len(src) && src[sc.pos] == '$' {
				sc.pos++
			}
			if tex != "" {
				r := makeInline("$"+tex+"$", st)
				r.math = p.formula(tex, false)
				if r.math == nil {
					r.code = true
				}
				runs = append(runs, r)
			}
			continue
		}

		// Scoped group { ... }
		if ch == '{' {
			flush()
			gPos := sc.pos
			if inner, ok := sc.readGroup(); ok {
				runs = append(runs, p.parseInline(inner, base+gPos+1, st)...)
				continue
			}
			sc.pos++
			continue
		}
		if ch == '}' {
			sc.pos++
			continue
		}

		// Commands starting with \
		if ch == '\\' {
			// \( ... \) inline math
			if sc.pos+1 < len(src) && src[sc.pos+1] == '(' {
				flush()
				sc.pos += 2
				end := strings.Index(src[sc.pos:], `\)`)
				var tex string
				if end >= 0 {
					tex = strings.TrimSpace(src[sc.pos : sc.pos+end])
					sc.pos += end + 2
				} else {
					tex = strings.TrimSpace(src[sc.pos:])
					sc.pos = len(src)
				}
				if tex != "" {
					r := makeInline("$"+tex+"$", st)
					r.math = p.formula(tex, false)
					if r.math == nil {
						r.code = true
					}
					runs = append(runs, r)
				}
				continue
			}

			// \\ line break
			if sc.pos+1 < len(src) && src[sc.pos+1] == '\\' {
				sc.pos += 2
				sc.skipStar()
				sc.readOptArg()
				buf.WriteByte('\n')
				continue
			}

			cmdPos := sc.pos
			cmd := sc.readCommand()
			p.handleInlineCommand(cmd, &sc, src, base+cmdPos, &st, &buf, &runs, flush)
			continue
		}

		buf.WriteByte(ch)
		sc.pos++
	}

	flush()
	return runs
}

var latexTextSymbols = map[string]string{
	"LaTeX":           "LaTeX",
	"LaTeXe":          "LaTeX2e",
	"TeX":             "TeX",
	"BibTeX":          "BibTeX",
	"ldots":           "…",
	"dots":            "…",
	"textellipsis":    "…",
	"textbackslash":   `\`,
	"textasciitilde":  "~",
	"textasciicircum": "^",
	"textendash":      "–",
	"textemdash":      "—",
	"textbullet":      "•",
	"textregistered":  "®",
	"texttrademark":   "™",
	"copyright":       "©",
	"textcopyright":   "©",
	"pounds":          "£",
	"euro":            "€",
	"S":               "§",
	"P":               "¶",
	"dag":             "†",
	"textdagger":      "†",
	"ddag":            "‡",
	"textdaggerdbl":   "‡",
	"quad":            "  ",
	"qquad":           "    ",
	"newline":         "\n",
	"linebreak":       "\n",
	"aa":              "å",
	"AA":              "Å",
	"ae":              "æ",
	"AE":              "Æ",
	"oe":              "œ",
	"OE":              "Œ",
	"o":               "ø",
	"O":               "Ø",
	"ss":              "ß",
	"l":               "ł",
	"L":               "Ł",
}

func (p *latexParser) handleInlineCommand(cmd string, sc *texScanner, src string, pos int, st *latexStyle, buf *strings.Builder, runs *[]markdownInline, flush func()) {
	// Single-character escaped symbols & accents.
	switch cmd {
	case "%", "&", "$", "#", "_", "{", "}":
		buf.WriteString(cmd)
		return
	case " ", "\t", "\n":
		buf.WriteByte(' ')
		return
	case ",", ";", ":":
		buf.WriteRune('\u2009')
		return
	case "!", "-": // negative thin space / discretionary hyphen
		return
	case "'", "`", "^", "\"", "~", "=", ".", "c", "v", "u", "H", "r", "k", "d", "b":
		if ch, ok := readAccentTarget(sc); ok {
			buf.WriteString(applyLatexAccent(cmd, ch))
		}
		return
	case "today":
		buf.WriteString(time.Now().Format("January 2, 2006"))
		return
	}

	// Logos and standard text symbols.
	if sym, ok := latexTextSymbols[cmd]; ok {
		buf.WriteString(sym)
		return
	}

	// Formatting commands with a {group} argument.
	switch cmd {
	case "textbf", "mathbf":
		p.inlineStyledGroup(sc, pos, *st, func(s *latexStyle) { s.bold = true }, flush, runs)
		return
	case "emph":
		p.inlineStyledGroup(sc, pos, *st, func(s *latexStyle) { s.italic = !s.italic }, flush, runs)
		return
	case "textit", "textsl", "mathit":
		p.inlineStyledGroup(sc, pos, *st, func(s *latexStyle) { s.italic = true }, flush, runs)
		return
	case "texttt", "mathtt", "code":
		p.inlineStyledGroup(sc, pos, *st, func(s *latexStyle) { s.code = true }, flush, runs)
		return
	case "underline", "uline":
		p.inlineStyledGroup(sc, pos, *st, func(s *latexStyle) { s.underline = true }, flush, runs)
		return
	case "sout", "st":
		p.inlineStyledGroup(sc, pos, *st, func(s *latexStyle) { s.strike = true }, flush, runs)
		return
	case "textsuperscript":
		p.inlineStyledGroup(sc, pos, *st, func(s *latexStyle) { s.script = 1 }, flush, runs)
		return
	case "textsubscript":
		p.inlineStyledGroup(sc, pos, *st, func(s *latexStyle) { s.script = -1 }, flush, runs)
		return
	case "textsc":
		p.inlineStyledGroup(sc, pos, *st, func(s *latexStyle) { s.small = true }, flush, runs)
		return
	case "textrm", "textsf", "textnormal", "mbox", "hbox", "mathrm", "text":
		p.inlineStyledGroup(sc, pos, *st, func(s *latexStyle) { s.italic = false; s.code = false }, flush, runs)
		return
	case "textcolor":
		sc.skipSpaces()
		col, _ := sc.readGroup()
		tone := parseLatexColor(col)
		p.inlineStyledGroup(sc, pos, *st, func(s *latexStyle) { s.tone = tone }, flush, runs)
		return
	case "IEEEPARstart":
		sc.skipSpaces()
		first, _ := sc.readGroup()
		sc.skipSpaces()
		rest, _ := sc.readGroup()
		flush()
		*runs = append(*runs, p.parseInline(first, pos, latexStyle{bold: true})...)
		*runs = append(*runs, p.parseInline(rest, pos, *st)...)
		return
	}

	// Declarative switches affecting the rest of the current group.
	switch cmd {
	case "bf", "bfseries":
		flush()
		st.bold = true
		return
	case "it", "itshape", "em", "sl", "slshape":
		flush()
		st.italic = true
		return
	case "tt", "ttfamily":
		flush()
		st.code = true
		return
	case "rm", "rmfamily", "normalfont", "upshape", "mdseries":
		flush()
		st.bold, st.italic, st.code = false, false, false
		return
	case "sc", "scshape", "footnotesize", "scriptsize", "tiny", "small":
		flush()
		st.small = true
		return
	case "normalsize", "large", "Large", "LARGE", "huge", "Huge":
		flush()
		st.small = false
		return
	case "color":
		flush()
		sc.skipSpaces()
		if col, ok := sc.readGroup(); ok {
			st.tone = parseLatexColor(col)
		}
		return
	}

	// Inline verbatim: \verb|...| or \lstinline|...|
	if cmd == "verb" || cmd == "lstinline" {
		sc.skipStar()
		if sc.pos < len(src) {
			delim := src[sc.pos]
			sc.pos++
			vStart := sc.pos
			if end := strings.IndexByte(src[sc.pos:], delim); end >= 0 {
				text := src[vStart : sc.pos+end]
				sc.pos += end + 1
				flush()
				r := makeInline(text, *st)
				r.code = true
				*runs = append(*runs, r)
			}
		}
		return
	}

	// Links: \href{url}{text}, \url{url}
	if cmd == "href" {
		sc.skipSpaces()
		u, ok1 := sc.readGroup()
		sc.skipSpaces()
		lbl, ok2 := sc.readGroup()
		if ok1 && ok2 {
			flush()
			linkRuns := p.parseInline(lbl, pos, *st)
			for i := range linkRuns {
				linkRuns[i].link = strings.TrimSpace(u)
			}
			*runs = append(*runs, linkRuns...)
		}
		return
	}
	if cmd == "url" {
		sc.skipSpaces()
		if u, ok := sc.readGroup(); ok {
			u = strings.TrimSpace(u)
			flush()
			r := makeInline(u, *st)
			r.link = u
			*runs = append(*runs, r)
		}
		return
	}

	// Cross-references: \ref, \eqref, \autoref, \cref, \Cref, \pageref
	switch cmd {
	case "ref", "eqref", "autoref", "cref", "Cref", "pageref":
		sc.skipStar()
		sc.skipSpaces()
		if key, ok := sc.readGroup(); ok {
			key = strings.TrimSpace(key)
			flush()
			lbl, found := p.labels[key]
			text := key
			anchor := ""
			if found {
				text = lbl.number
				anchor = "#" + lbl.anchor
			}
			switch cmd {
			case "eqref":
				text = "(" + text + ")"
			case "autoref", "Cref":
				if found && lbl.kind != "" {
					text = strings.ToUpper(lbl.kind[:1]) + lbl.kind[1:] + " " + text
				}
			case "cref":
				if found && lbl.kind != "" {
					text = lbl.kind + " " + text
				}
			}
			r := makeInline(text, *st)
			r.link = anchor
			*runs = append(*runs, r)
		}
		return
	}

	// Citations: \cite[opt]{k1,k2}, \citep, \citet, \autocite
	switch cmd {
	case "cite", "citep", "citet", "autocite", "parencite", "textcite":
		sc.skipSpaces()
		opt, _ := sc.readOptArg()
		sc.skipSpaces()
		if keysStr, ok := sc.readGroup(); ok {
			flush()
			*runs = append(*runs, makeInline("[", *st))
			written := 0
			for k := range strings.SplitSeq(keysStr, ",") {
				k = strings.TrimSpace(k)
				if k == "" {
					continue
				}
				if written > 0 {
					*runs = append(*runs, makeInline(", ", *st))
				}
				written++
				r := makeInline(k, *st)
				if ci, found := p.cites[k]; found {
					r.text = ci.label
					r.link = "#" + ci.anchor
				}
				*runs = append(*runs, r)
			}
			if opt = strings.TrimSpace(opt); opt != "" {
				*runs = append(*runs, makeInline(", ", *st))
				*runs = append(*runs, p.parseInline(opt, pos, *st)...)
			}
			*runs = append(*runs, makeInline("]", *st))
		}
		return
	}

	// Footnotes: \footnote{...}, \thanks{...}
	if cmd == "footnote" || cmd == "thanks" {
		sc.skipSpaces()
		sc.readOptArg()
		sc.skipSpaces()
		if noteText, ok := sc.readGroup(); ok {
			flush()
			idx := len(p.footnotes) + 1
			noteRuns := p.parseInline(noteText, pos, latexStyle{})
			p.footnotes = append(p.footnotes, latexFootnote{
				index: idx,
				runs:  noteRuns,
				line:  p.lineOf(pos),
			})
			p.pendingAnchors = append(p.pendingAnchors, markdownFootnoteRef(idx, 0))
			r := makeInline(markdownSuperscript(strconv.Itoa(idx)), *st)
			r.link = "#user-content-fn-" + strconv.Itoa(idx)
			*runs = append(*runs, r)
		}
		return
	}

	// Labels inside inline text: attach to pendingAnchors silently.
	if cmd == "label" {
		sc.skipSpaces()
		if key, ok := sc.readGroup(); ok {
			if k := strings.TrimSpace(key); k != "" {
				p.pendingAnchors = append(p.pendingAnchors, labelAnchor(k))
			}
		}
		return
	}

	// Ignored layout/control commands.
	switch cmd {
	case "noindent", "indent", "relax", "protect", "centering", "raggedright", "raggedleft", "hfill", "vfill", "smallskip", "medskip", "bigskip":
		return
	case "hspace", "vspace", "phantom", "hphantom", "vphantom", "index":
		sc.skipStar()
		sc.skipSpaces()
		sc.readGroup()
		return
	}

	// User-defined macro expansion (with depth limit).
	if m, ok := p.macros[cmd]; ok && p.macroDepth < 8 {
		var args []string
		for range m.args {
			sc.skipSpaces()
			a, _ := sc.readGroup()
			args = append(args, a)
		}
		expanded := m.body
		for i, a := range args {
			expanded = strings.ReplaceAll(expanded, "#"+strconv.Itoa(i+1), a)
		}
		flush()
		p.macroDepth++
		*runs = append(*runs, p.parseInline(expanded, pos, *st)...)
		p.macroDepth--
		return
	}

	// Unknown command: if followed by {group}, render its group content so text isn't lost.
	sc.skipInlineSpaces()
	if sc.pos < len(src) && src[sc.pos] == '{' {
		if inner, ok := sc.readGroup(); ok {
			flush()
			*runs = append(*runs, p.parseInline(inner, pos, *st)...)
		}
	}
}

func (p *latexParser) inlineStyledGroup(sc *texScanner, pos int, base latexStyle, mod func(*latexStyle), flush func(), runs *[]markdownInline) {
	sc.skipSpaces()
	if inner, ok := sc.readGroup(); ok {
		flush()
		next := base
		mod(&next)
		*runs = append(*runs, p.parseInline(inner, pos, next)...)
	}
}

func makeInline(text string, st latexStyle) markdownInline {
	return markdownInline{
		text:      text,
		bold:      st.bold,
		italic:    st.italic,
		code:      st.code,
		underline: st.underline,
		strike:    st.strike,
		small:     st.small,
		script:    st.script,
		tone:      st.tone,
	}
}

func parseLatexColor(name string) uint8 {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "red", "crimson", "darkred", "maroon":
		return toneRed
	case "blue", "navy", "darkblue", "cyan", "teal":
		return toneBlue
	case "green", "darkgreen", "olive", "lime":
		return toneGreen
	case "orange", "yellow", "brown", "amber":
		return toneOrange
	case "gray", "grey", "darkgray", "lightgray":
		return toneMuted
	}
	return toneNone
}

func trimInlineSpace(runs []markdownInline) []markdownInline {
	for len(runs) > 0 && runs[0].bitmap == nil && runs[0].math == nil {
		runs[0].text = strings.TrimLeft(runs[0].text, " \t")
		if runs[0].text != "" {
			break
		}
		runs = runs[1:]
	}
	for len(runs) > 0 {
		last := &runs[len(runs)-1]
		if last.bitmap != nil || last.math != nil {
			break
		}
		last.text = strings.TrimRight(last.text, " \t")
		if last.text != "" {
			break
		}
		runs = runs[:len(runs)-1]
	}
	return runs
}

func isURLStop(ch byte) bool {
	return ch <= ' ' || ch == '}' || ch == '{' || ch == ']' || ch == '"' || ch == '\'' || ch == '<' || ch == '>' || ch == '\\'
}

// splitLatexRows splits a LaTeX tabular/title body on top-level \\ row breaks.
func splitLatexRows(s string) []string {
	var out []string
	sc := texScanner{s: s}
	depth := 0
	start := 0
	for sc.pos < len(s) {
		ch := s[sc.pos]
		if ch == '%' {
			sc.skipComment()
			continue
		}
		if ch == '{' {
			depth++
			sc.pos++
			continue
		}
		if ch == '}' {
			if depth > 0 {
				depth--
			}
			sc.pos++
			continue
		}
		if ch == '\\' {
			if sc.pos+1 < len(s) && s[sc.pos+1] == '\\' && depth == 0 {
				out = append(out, s[start:sc.pos])
				sc.pos += 2
				sc.skipStar()
				sc.readOptArg()
				start = sc.pos
				continue
			}
			sc.pos = min(sc.pos+2, len(s))
			continue
		}
		sc.pos++
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}

// splitLatexCells splits a tabular row on top-level & separators.
func splitLatexCells(s string) []string {
	var out []string
	depth := 0
	inMath := false
	start := 0
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if ch == '\\' && i+1 < len(s) {
			i++
			continue
		}
		if ch == '%' && !inMath {
			for i < len(s) && s[i] != '\n' {
				i++
			}
			continue
		}
		if ch == '$' {
			inMath = !inMath
			continue
		}
		if ch == '{' {
			depth++
			continue
		}
		if ch == '}' {
			if depth > 0 {
				depth--
			}
			continue
		}
		if ch == '&' && depth == 0 && !inMath {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	out = append(out, s[start:])
	return out
}

// splitLatexCommand splits s on top-level occurrences of \cmd (e.g. \and).
func splitLatexCommand(s, target string) []string {
	var out []string
	sc := texScanner{s: s}
	depth := 0
	start := 0
	for sc.pos < len(s) {
		ch := s[sc.pos]
		if ch == '%' {
			sc.skipComment()
			continue
		}
		if ch == '{' {
			depth++
			sc.pos++
			continue
		}
		if ch == '}' {
			if depth > 0 {
				depth--
			}
			sc.pos++
			continue
		}
		if ch == '\\' {
			cmdPos := sc.pos
			cmd := sc.readCommand()
			if depth == 0 && cmd == target {
				out = append(out, s[start:cmdPos])
				start = sc.pos
			}
			continue
		}
		sc.pos++
	}
	out = append(out, s[start:])
	return out
}

// texScanner is a lightweight brace-aware scanner over LaTeX source text.
type texScanner struct {
	s   string
	pos int
}

func (sc *texScanner) skipComment() {
	for sc.pos < len(sc.s) && sc.s[sc.pos] != '\n' {
		sc.pos++
	}
	if sc.pos < len(sc.s) && sc.s[sc.pos] == '\n' {
		sc.pos++
		// In TeX, % at end of line also consumes leading horizontal space on the next line.
		for sc.pos < len(sc.s) && (sc.s[sc.pos] == ' ' || sc.s[sc.pos] == '\t') {
			sc.pos++
		}
	}
}

func (sc *texScanner) skipInlineSpaces() {
	for sc.pos < len(sc.s) && (sc.s[sc.pos] == ' ' || sc.s[sc.pos] == '\t') {
		sc.pos++
	}
}

func (sc *texScanner) skipSpaces() {
	for sc.pos < len(sc.s) {
		switch sc.s[sc.pos] {
		case ' ', '\t', '\r', '\n':
			sc.pos++
		case '%':
			sc.skipComment()
		default:
			return
		}
	}
}

func (sc *texScanner) skipStar() bool {
	if sc.pos < len(sc.s) && sc.s[sc.pos] == '*' {
		sc.pos++
		return true
	}
	return false
}

// readCommand reads a \command starting at sc.pos (which must be '\').
func (sc *texScanner) readCommand() string {
	if sc.pos >= len(sc.s) || sc.s[sc.pos] != '\\' {
		return ""
	}
	sc.pos++
	if sc.pos >= len(sc.s) {
		return ""
	}
	start := sc.pos
	r, size := utf8.DecodeRuneInString(sc.s[sc.pos:])
	if !unicode.IsLetter(r) {
		sc.pos += size
		return sc.s[start:sc.pos]
	}
	for sc.pos < len(sc.s) {
		r, size = utf8.DecodeRuneInString(sc.s[sc.pos:])
		if !unicode.IsLetter(r) && r != '@' {
			break
		}
		sc.pos += size
	}
	return sc.s[start:sc.pos]
}

func (sc *texScanner) peekCmd(name string) bool {
	if sc.pos >= len(sc.s) || sc.s[sc.pos] != '\\' {
		return false
	}
	cp := *sc
	return cp.readCommand() == name
}

// readGroup reads a balanced { ... } group, returning its inner text.
func (sc *texScanner) readGroup() (string, bool) {
	if sc.pos >= len(sc.s) || sc.s[sc.pos] != '{' {
		return "", false
	}
	sc.pos++
	start := sc.pos
	depth := 1
	for sc.pos < len(sc.s) && depth > 0 {
		switch sc.s[sc.pos] {
		case '\\':
			sc.pos = min(sc.pos+2, len(sc.s))
			continue
		case '%':
			for sc.pos < len(sc.s) && sc.s[sc.pos] != '\n' {
				sc.pos++
			}
			continue
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				inner := sc.s[start:sc.pos]
				sc.pos++
				return inner, true
			}
		}
		sc.pos++
	}
	return sc.s[start:sc.pos], true
}

// readOptArg reads a balanced [ ... ] optional argument, returning its inner text.
func (sc *texScanner) readOptArg() (string, bool) {
	if sc.pos >= len(sc.s) || sc.s[sc.pos] != '[' {
		return "", false
	}
	sc.pos++
	start := sc.pos
	bDepth, gDepth := 1, 0
	for sc.pos < len(sc.s) && bDepth > 0 {
		switch sc.s[sc.pos] {
		case '\\':
			sc.pos = min(sc.pos+2, len(sc.s))
			continue
		case '{':
			gDepth++
		case '}':
			if gDepth > 0 {
				gDepth--
			}
		case '[':
			if gDepth == 0 {
				bDepth++
			}
		case ']':
			if gDepth == 0 {
				bDepth--
				if bDepth == 0 {
					inner := sc.s[start:sc.pos]
					sc.pos++
					return inner, true
				}
			}
		}
		sc.pos++
	}
	return sc.s[start:sc.pos], true
}

// readEnvironment reads until the matching \end{name}, handling nested
// environments of the same name.
func (sc *texScanner) readEnvironment(name string) (content string, endPos int, ok bool) {
	start := sc.pos
	depth := 1
	verbatim := name == "verbatim" || name == "lstlisting" || name == "minted"
	for sc.pos < len(sc.s) {
		if !verbatim && sc.s[sc.pos] == '%' {
			sc.skipComment()
			continue
		}
		if sc.s[sc.pos] == '\\' {
			cmdPos := sc.pos
			cmd := sc.readCommand()
			if cmd == "begin" && !verbatim {
				sc.skipInlineSpaces()
				if e, okE := sc.readGroup(); okE && strings.TrimSpace(e) == name {
					depth++
				}
				continue
			}
			if cmd == "end" {
				sc.skipInlineSpaces()
				if e, okE := sc.readGroup(); okE && strings.TrimSpace(e) == name {
					depth--
					if depth == 0 {
						return sc.s[start:cmdPos], sc.pos, true
					}
				}
				continue
			}
			continue
		}
		sc.pos++
	}
	return sc.s[start:], sc.pos, true
}

func readAccentTarget(sc *texScanner) (string, bool) {
	sc.skipInlineSpaces()
	if g, ok := sc.readGroup(); ok {
		return strings.TrimSpace(g), true
	}
	if sc.pos < len(sc.s) {
		r, size := utf8.DecodeRuneInString(sc.s[sc.pos:])
		sc.pos += size
		return string(r), true
	}
	return "", false
}

var latexAccents = map[string]map[string]string{
	"'":  {"a": "á", "e": "é", "i": "í", "o": "ó", "u": "ú", "y": "ý", "c": "ć", "n": "ń", "s": "ś", "z": "ź", "A": "Á", "E": "É", "I": "Í", "O": "Ó", "U": "Ú", "Y": "Ý"},
	"`":  {"a": "à", "e": "è", "i": "ì", "o": "ò", "u": "ù", "A": "À", "E": "È", "I": "Ì", "O": "Ò", "U": "Ù"},
	"^":  {"a": "â", "e": "ê", "i": "î", "o": "ô", "u": "û", "A": "Â", "E": "Ê", "I": "Î", "O": "Ô", "U": "Û"},
	"\"": {"a": "ä", "e": "ë", "i": "ï", "o": "ö", "u": "ü", "y": "ÿ", "A": "Ä", "E": "Ë", "I": "Ï", "O": "Ö", "U": "Ü"},
	"~":  {"a": "ã", "n": "ñ", "o": "õ", "A": "Ã", "N": "Ñ", "O": "Õ"},
	"c":  {"c": "ç", "C": "Ç", "s": "ş", "S": "Ş"},
	"v":  {"c": "č", "s": "š", "z": "ž", "r": "ř", "C": "Č", "S": "Š", "Z": "Ž"},
	"u":  {"a": "ă", "g": "ğ", "A": "Ă", "G": "Ğ"},
	"=":  {"a": "ā", "e": "ē", "i": "ī", "o": "ō", "u": "ū"},
	".":  {"z": "ż", "Z": "Ż"},
	"H":  {"o": "ő", "u": "ű", "O": "Ő", "U": "Ű"},
	"r":  {"a": "å", "A": "Å", "u": "ů", "U": "Ů"},
}

func applyLatexAccent(cmd, target string) string {
	target = strings.TrimPrefix(target, `\`)
	if table, ok := latexAccents[cmd]; ok {
		if ch, ok := table[target]; ok {
			return ch
		}
	}
	return target
}

// latexPlainHeading strips LaTeX inline markup from a section title so
// breadcrumbs and outline menus show clean plain text, as Markdown headings do.
func latexPlainHeading(title string) string {
	var p latexParser
	runs := p.parseInline(title, 0, latexStyle{})
	var b strings.Builder
	for _, r := range runs {
		b.WriteString(r.text)
	}
	return strings.TrimSpace(headingSpaces.ReplaceAllString(b.String(), " "))
}
