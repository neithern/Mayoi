package symbols

import (
	"testing"

	"github.com/egoist/mygo/ui"
)

func TestDeclare(t *testing.T) {
	for _, tc := range []struct {
		line, name, kind, detail string
	}{
		{"func main() {", "main", "function", "()"},
		{"func (a *app) editorView(c *ui.Context, d *document) {", "editorView", "method", "(c *ui.Context, d *document) · app"},
		{"type palette struct {", "palette", "class", "struct"},
		{"export async function load(url: string): Promise<void> {", "load", "function", "(url: string): Promise<void>"},
		{"    def run(self):", "run", "method", "(self)"},
		{"class Foo(Base):", "Foo", "class", "(Base)"},
		{"pub(crate) fn parse<'a>(s: &'a str) -> Result<()> {", "parse", "function", "<'a>(s: &'a str) -> Result<()>"},
		{"interface Props {", "Props", "interface", ""},
	} {
		sym, ok := declare(tc.line)
		if !ok || sym.Name != tc.name || sym.Kind != tc.kind || sym.Detail != tc.detail {
			t.Errorf("%q: %+v %v", tc.line, sym, ok)
		}
	}
	for _, line := range []string{"x := func() {}", "	func() {", "type (", "// func comment()", "	return function() {"} {
		if sym, ok := declare(line); ok {
			t.Errorf("%q declares %+v", line, sym)
		}
	}
}

func TestFindLaTeX(t *testing.T) {
	src := "% \\section{Commented}\n\\section{section}\n\\subsection[Intro]{Intro} \\label{sub:intro}\n"
	syms := FindLaTeX(ui.NewTextBuffer(src).Snapshot())
	if len(syms) != 2 {
		t.Fatalf("got %d symbols, want 2: %+v", len(syms), syms)
	}
	if syms[0].Name != "section" || syms[0].Col != 9 || syms[0].Detail != "##" {
		t.Errorf("syms[0] = %+v, want Name=section Col=9 Detail=##", syms[0])
	}
	if syms[1].Name != "Intro" || syms[1].Col != 19 || syms[1].Detail != "###" {
		t.Errorf("syms[1] = %+v, want Name=Intro Col=19 Detail=###", syms[1])
	}
}
