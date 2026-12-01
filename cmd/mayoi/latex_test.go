package main

import (
	"strings"
	"testing"

	east "github.com/yuin/goldmark/extension/ast"
)

// latexFixture is a LaTeX document with the parts the Reading view
// draws, its backslashes written as @ and put back by latexSource.
const latexFixture = `@documentclass{article}
@title{A Demo}
@author{Ann @and Bob}
@date{2026}
@begin{document}
@maketitle

@section{Intro}
Text with @textbf{bold}, @textit{italic}, @texttt{code} and $x^2$.

@subsection{More}
@begin{itemize}
@item One
@item Two
@end{itemize}

@begin{enumerate}
@item First
@item Second
@end{enumerate}

@begin{equation}
E = mc^2 @label{eq:e}
@end{equation}

See @ref{eq:e} and @cite{knuth}.

@begin{table}[h]
@begin{tabular}{lcr}
a & b & c @@
d & e & f @@
@end{tabular}
@end{table}

@begin{figure}[h]
@includegraphics[width=0.5@textwidth]{missing.png}
@caption{A figure}
@end{figure}

@begin{quote}
Quoted text.
@end{quote}

@begin{verbatim}
plain code
@end{verbatim}

@begin{theorem}
Every statement holds.
@end{theorem}

Text with a footnote@footnote{The note.}.

@section*{Unnumbered}

@end{document}
`

// slash is the backslash of LaTeX, which the fixture writes as @.
const slash = string(rune(92))

func parseLatexFixture(t *testing.T) []markdownBlock {
	t.Helper()
	src := strings.ReplaceAll(latexFixture, "@", slash)
	return parseLaTeX([]byte(src), "/tmp/demo.tex", "", nil, &markdownCache{math: true})
}

func TestLaTeXHeadings(t *testing.T) {
	blocks := parseLatexFixture(t)
	var titles []string
	levels := map[string]int{}
	for _, b := range blocks {
		if b.kind != markdownHeading {
			continue
		}
		text := markdownRunsText(b.runs)
		titles = append(titles, text)
		levels[text] = b.level
	}
	joined := strings.Join(titles, "|")
	for _, want := range []string{"A Demo", "1 Intro", "More", "Unnumbered"} {
		if !strings.Contains(joined, want) {
			t.Errorf("heading %q missing from %q", want, joined)
		}
	}
	if levels["1 Intro"] != 2 {
		t.Errorf("section level = %d, want 2", levels["1 Intro"])
	}
	if l := levels["Unnumbered"]; l != 2 {
		t.Errorf("starred section level = %d, want 2", l)
	}
}

func TestLaTeXInline(t *testing.T) {
	blocks := parseLatexFixture(t)
	var bold, italic, code, math, image bool
	for _, b := range blocks {
		for _, r := range b.runs {
			bold = bold || r.bold && r.text == "bold"
			italic = italic || r.italic && r.text == "italic"
			code = code || r.code && r.text == "code"
			math = math || r.math != nil && r.text == "$x^2$"
			image = image || r.image == "missing.png"
		}
	}
	if !bold || !italic || !code || !math || !image {
		t.Errorf("bold=%v italic=%v code=%v math=%v image=%v", bold, italic, code, math, image)
	}
}

func TestLaTeXTables(t *testing.T) {
	blocks := parseLatexFixture(t)
	head, body := 0, 0
	var aligns []east.Alignment
	for _, b := range blocks {
		switch b.kind {
		case markdownTableHeader:
			head++
			aligns = b.aligns
		case markdownTable:
			body++
		}
	}
	if head != 1 || body != 1 {
		t.Fatalf("table = %d header / %d rows, want 1 / 1", head, body)
	}
	if len(aligns) != 3 || aligns[0] != east.AlignLeft || aligns[1] != east.AlignCenter || aligns[2] != east.AlignRight {
		t.Errorf("aligns = %v", aligns)
	}
}

func TestLaTeXDisplayMath(t *testing.T) {
	blocks := parseLatexFixture(t)
	var found bool
	for _, b := range blocks {
		if b.kind != markdownMathBlock {
			continue
		}
		found = true
		if b.formula == nil || b.formula.err != "" {
			t.Errorf("formula = %+v", b.formula)
		}
		if markdownRunsText(b.runs) != "E = mc^2" {
			t.Errorf("tex = %q", markdownRunsText(b.runs))
		}
		if b.equation == "" {
			t.Errorf("a numbered equation has no number")
		}
	}
	if !found {
		t.Fatal("no display math")
	}
}

// TestLaTeXBlockLines: every block carries the line of the source it is
// drawn from, which the Reading view scrolls with.
func TestLaTeXBlockLines(t *testing.T) {
	blocks := parseLatexFixture(t)
	if len(blocks) < 8 {
		t.Fatalf("%d blocks, want more", len(blocks))
	}
	lines := strings.Split(strings.ReplaceAll(latexFixture, "@", slash), lineBreak)
	for i, b := range blocks {
		if b.line < 0 || b.line >= len(lines) {
			t.Errorf("block %d on line %d, of %d lines", i, b.line, len(lines))
		}
	}
}

// lineBreak is the line break of the fixture.
const lineBreak = string(rune(10))

func TestLaTeXWords(t *testing.T) {
	blocks := parseLatexFixture(t)
	words, minutes := markdownWords(blocks)
	if words == 0 || minutes == 0 {
		t.Errorf("words=%d minutes=%d", words, minutes)
	}
}

func TestLaTeXPlainHeadingWithMath(t *testing.T) {
	// Headings containing inline math must not panic when cache is nil.
	got := latexPlainHeading(`Properties of \textbf{$L^2$} Spaces`)
	if got != "Properties of $L^2$ Spaces" {
		t.Errorf("latexPlainHeading = %q", got)
	}
}

func TestLaTeXTrailingBackslashNoPanic(t *testing.T) {
	// Unclosed groups or optional args ending with a backslash must not panic.
	for _, src := range []string{`\textbf{abc\`, `\cite[opt\`, `a \\ b\`} {
		_ = parseLaTeX([]byte(src), "/tmp/edge.tex", "", nil, nil)
	}
}

func TestLaTeXFootnoteBackLinkAnchor(t *testing.T) {
	blocks := parseLatexFixture(t)
	wantAnchor := markdownFootnoteRef(1, 0)
	var sawAnchor, sawBackLink bool
	for _, b := range blocks {
		for _, a := range b.anchors {
			if a == wantAnchor {
				sawAnchor = true
			}
		}
		if b.footnote {
			for _, r := range b.runs {
				if r.link == "#"+wantAnchor {
					sawBackLink = true
				}
			}
		}
	}
	if !sawAnchor || !sawBackLink {
		t.Errorf("footnote anchor=%v backLink=%v (want %q)", sawAnchor, sawBackLink, wantAnchor)
	}
}
