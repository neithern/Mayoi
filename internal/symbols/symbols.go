// Package symbols finds the declarations of a text, in most languages,
// which go to symbol lists.
package symbols

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
)

// Symbol is a declaration of a document, as go to symbol lists it: the
// line it is on, its name, which quick open matches, and its kind.
type Symbol struct {
	Line   int
	Name   string
	Detail string // the rest of the declaration, shortened
	Kind   string
	Depth  int // how far it is indented, in columns
	Col    int // where the name starts on its line, in runes
}

// declaration finds the lines that declare something, in most languages:
// a keyword, after modifiers, then a name.
var declaration = regexp.MustCompile(`^(\s*)(?:(?:export|pub(?:\([^)]*\))?|public|private|protected|internal|static|async|abstract|final|default|override|open|sealed|data|inline|unsafe|extern|declare)\s+)*(func|def|class|type|fn|function|interface|struct|enum|trait|impl|module|object|protocol|extension|union|macro)\b\s*(.*)$`)

// mdHeading finds a heading of Markdown.
var mdHeading = regexp.MustCompile(`^(#{1,6})\s+(.+?)\s*#*\s*$`)

// latexHeading finds a sectioning command of LaTeX.
var latexHeading = regexp.MustCompile(`^\s*\\(part|chapter|section|subsection|subsubsection|paragraph|subparagraph)\*?(?:\[[^\]]*\])?\{([^\n]+)\}`)

// headingLevels are how deep a sectioning command of LaTeX is, as the
// marks of a Markdown heading say, 0 for one that is none.
var headingLevels = map[string]int{
	"part": 1, "chapter": 1, "section": 2, "subsection": 3, "subsubsection": 4, "paragraph": 5, "subparagraph": 6,
}

// FindLaTeX lists the sectioning commands of a LaTeX text as the
// headings of a Markdown one, so that go to symbol and the breadcrumbs
// read both alike.
func FindLaTeX(snap ui.TextSnapshot) []Symbol {
	if snap.LineCount() > maxLines {
		return nil
	}
	var out []Symbol
	for i := range snap.LineCount() {
		s, e := snap.LineRange(i)
		if e-s > 400 {
			continue
		}
		text := snap.Slice(s, e)
		if strings.HasPrefix(strings.TrimSpace(text), "%") {
			continue
		}
		idx := latexHeading.FindStringSubmatchIndex(text)
		if idx == nil {
			continue
		}
		level, ok := headingLevels[text[idx[2]:idx[3]]]
		if !ok {
			continue
		}
		rawTitle := text[idx[4]:idx[5]]
		name := latexGroupTitle(rawTitle)
		if name == "" {
			continue
		}
		// Advance past any leading whitespace trimmed from the group title.
		titleStart := idx[4] + (len(rawTitle) - len(strings.TrimLeftFunc(rawTitle, unicode.IsSpace)))
		col := utf8.RuneCountInString(text[:titleStart])
		out = append(out, Symbol{Line: i, Name: name, Detail: strings.Repeat("#", level), Kind: "heading", Depth: 2 * (level - 1), Col: col})
	}
	return out
}

// latexGroupTitle is the title of a sectioning command, up to the brace
// that closes it, which may hold braces of its own.
func latexGroupTitle(s string) string {
	depth := 1
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return strings.TrimSpace(s[:i])
			}
		}
	}
	return strings.TrimSpace(s)
}

// maxLines is the longest document whose symbols are listed.
const maxLines = 200_000

// Find lists the declarations of a text, or, in Markdown, its headings.
func Find(snap ui.TextSnapshot, markdown bool) []Symbol {
	if snap.LineCount() > maxLines {
		return nil
	}
	var out []Symbol
	fence := false
	for i := range snap.LineCount() {
		s, e := snap.LineRange(i)
		if e-s > 400 {
			continue
		}
		text := snap.Slice(s, e)
		if markdown {
			if strings.HasPrefix(text, "```") {
				fence = !fence
			}
			if m := mdHeading.FindStringSubmatch(text); m != nil && !fence {
				out = append(out, Symbol{Line: i, Name: m[2], Detail: m[1], Kind: "heading", Depth: 2 * (len(m[1]) - 1)})
			}
			continue
		}
		if sym, ok := declare(text); ok {
			sym.Line = i
			if at := strings.Index(text, sym.Name); at >= 0 {
				sym.Col = utf8.RuneCountInString(text[:at])
			}
			out = append(out, sym)
		}
	}
	return out
}

// declare reads a line declaring something: its name and kind.
func declare(text string) (Symbol, bool) {
	m := declaration.FindStringSubmatch(text)
	if m == nil {
		return Symbol{}, false
	}
	kw, rest := m[2], m[3]
	// A method's receiver comes first in Go: func (a *app) name(…).
	receiver := ""
	if kw == "func" && strings.HasPrefix(rest, "(") {
		if end := strings.IndexByte(rest, ')'); end > 0 {
			if f := strings.Fields(rest[1:end]); len(f) > 0 {
				receiver = strings.TrimLeft(f[len(f)-1], "*")
			}
			rest = strings.TrimSpace(rest[end+1:])
		}
	}
	name := rest
	if end := strings.IndexFunc(rest, func(r rune) bool { return !isWordRune(r) && r != '$' && r != '.' && r != '!' }); end >= 0 {
		name = rest[:end]
	}
	if name == "" || kw == "type" && rest != "" && rest[0] == '(' {
		return Symbol{}, false // an anonymous function, or a group of types
	}
	// The rest of the declaration, as a function's parameters, and the
	// type a method is of.
	detail := strings.TrimSpace(strings.TrimRight(strings.TrimSpace(rest[len(name):]), "{:"))
	if len(detail) > 100 {
		detail = detail[:97] + "…"
	}
	if receiver != "" {
		detail = strings.TrimSpace(detail + " · " + receiver)
	}
	kind := kw
	switch kw {
	case "def", "fn", "function", "func":
		kind = "function"
		if strings.Contains(m[0], "func (") || len(m[1]) > 0 && kw == "def" {
			kind = "method"
		}
	case "struct", "union", "object", "class", "impl", "extension", "module":
		kind = "class"
	case "interface", "trait", "protocol":
		kind = "interface"
	case "type":
		// Go's types say what they are after their name.
		switch f := strings.Fields(detail); {
		case len(f) > 0 && f[0] == "struct":
			kind = "class"
		case len(f) > 0 && f[0] == "interface":
			kind = "interface"
		}
	}
	return Symbol{Name: name, Detail: detail, Kind: kind, Depth: columns(m[1])}, true
}

func isWordRune(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) }

// tabWidth is the columns of a tab, as the editor shows it.
const tabWidth = 4

// columns is how wide s is, in columns, with its tabs.
func columns(s string) int {
	col := 0
	for _, r := range s {
		if r == '\t' {
			col += tabWidth - col%tabWidth
		} else {
			col++
		}
	}
	return col
}
