package main

import (
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const mdPreviewPlugin = `{
  "name": "mdprev", "main": "main.ts", "activation": ["onPreview:mdprev.preview"],
  "contributes": {
    "previews": [{"id": "mdprev.preview", "pattern": "*.demo", "output": "markdown"}]
  }
}`

const mdPreviewMain = `import { previews } from "mayoi";
previews.register("mdprev.preview", (text) => {
  if (text.includes("BOOM")) throw new Error("render failed");
  return "# " + text.trim() + "\n\n> [!ABSTRACT] Abstract\n> Inline $\\mu_0$ and display:\n\n$$\na + b = \\gamma \\tag{1}\n$$\n\n![Pic](fig.png)\n";
});
`

func TestPluginMarkdownPreviewFullRenderer(t *testing.T) {
	hs := newHarness(t, false)
	withPlugins(hs, map[string]map[string]string{
		"mdprev": {"plugin.json": mdPreviewPlugin, "main.ts": mdPreviewMain},
	})
	a := hs.a

	// Create a local PNG beside the .demo file to verify relative image resolution.
	imgPath := hs.path("fig.png")
	img := image.NewRGBA(image.Rect(0, 0, 16, 12))
	img.Set(0, 0, color.RGBA{0, 128, 255, 255})
	f, err := os.Create(imgPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
	f.Close()

	demo := hs.path("sample.demo")
	if err := os.WriteFile(demo, []byte("Hello Plugin\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	a.openFile(demo, true)
	hs.settle()
	d := a.activeEditor()
	if !canPreview(d.document) {
		t.Fatal("expected .demo file to be previewable")
	}

	a.togglePreview()
	hs.until("markdown plugin preview", func() bool {
		return d.preview != nil && d.preview.loaded && d.preview.markdown != nil && len(d.preview.markdown.blocks) > 0
	})
	hs.settle()

	m := d.preview.markdown
	if !hs.tt.HasText("Hello Plugin") {
		t.Fatal("rendered heading not shown")
	}
	var sawAbstract, sawMathBlock, sawInlineMath, sawImg bool
	for _, b := range m.blocks {
		if b.kind == markdownAlertTitle && b.alert == alertAbstract {
			sawAbstract = true
		}
		if b.kind == markdownMathBlock && b.formula != nil && b.formula.err == "" && b.formula.svg != nil {
			sawMathBlock = true
		}
		if b.kind == markdownImageBlock && len(b.runs) == 1 && b.runs[0].bitmap != nil {
			sawImg = true
		}
		for _, r := range b.runs {
			if r.math != nil && r.math.err == "" && r.math.svg != nil {
				sawInlineMath = true
			}
		}
	}
	if !sawAbstract || !sawMathBlock || !sawInlineMath || !sawImg {
		t.Fatalf("missing rich Markdown features: abstract=%v mathBlock=%v inlineMath=%v img=%v",
			sawAbstract, sawMathBlock, sawInlineMath, sawImg)
	}
	if m.words == 0 {
		t.Error("expected non-zero word count for plugin markdown preview")
	}

	// Verify live edit updates the preview.
	d.buf.Replace(0, d.buf.Len(), "Updated Title\n")
	hs.until("updated markdown preview", func() bool {
		return len(m.blocks) > 0 && strings.Contains(markdownRunsText(m.blocks[0].runs), "Updated Title")
	})

	// Verify error handling when plugin throws.
	d.buf.Replace(0, d.buf.Len(), "BOOM\n")
	hs.until("plugin preview error", func() bool {
		return d.preview.err != ""
	})
	if !strings.Contains(d.preview.err, "render failed") {
		t.Fatalf("preview err = %q, want render failed", d.preview.err)
	}
}

func TestExternalLaTeXPluginWithIEEETemplate(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home dir")
	}
	pluginDir := filepath.Join(home, ".mayoi", "plugins", "latex-preview")
	manifestData, err := os.ReadFile(filepath.Join(pluginDir, "plugin.json"))
	if err != nil {
		t.Skip("external latex-preview plugin not installed")
	}
	mainData, err := os.ReadFile(filepath.Join(pluginDir, "main.ts"))
	if err != nil {
		t.Skip("external latex-preview main.ts not installed")
	}

	const ieeePath = "/Users/nanling/Downloads/IEEE-conference-template-062824/IEEE-conference-template-062824.tex"
	if _, err := os.Stat(ieeePath); err != nil {
		t.Skip("IEEE template not present")
	}

	hs := newHarness(t, false)
	withPlugins(hs, map[string]map[string]string{
		"latex-preview": {
			"plugin.json": string(manifestData),
			"main.ts":     string(mainData),
		},
	})
	a := hs.a
	a.openFile(ieeePath, true)
	hs.settle()
	d := a.activeEditor()
	if !canPreview(d.document) {
		t.Fatal("IEEE .tex file not previewable with latex-preview plugin")
	}
	a.togglePreview()
	hs.until("IEEE LaTeX preview", func() bool {
		return d.preview != nil && d.preview.loaded && d.preview.markdown != nil && len(d.preview.markdown.blocks) > 0
	})
	hs.settle()
	if d.preview.err != "" {
		t.Fatalf("plugin preview error: %s", d.preview.err)
	}

	m := d.preview.markdown
	if len(m.blocks) < 35 {
		t.Fatalf("got %d blocks, want >= 35", len(m.blocks))
	}
	var sawTitle, sawAbstract, sawMath, sawInlineMath, sawTable, sawImg, sawBib, sawFootnote bool
	for _, b := range m.blocks {
		txt := markdownRunsText(b.runs)
		if b.kind == markdownHeading && strings.Contains(txt, "Conference Paper Title") {
			sawTitle = true
		}
		if b.kind == markdownAlertTitle && b.alert == alertAbstract {
			sawAbstract = true
		}
		if b.kind == markdownMathBlock && b.formula != nil && b.formula.err == "" && b.formula.svg != nil {
			sawMath = true
		}
		if b.kind == markdownTableHeader {
			sawTable = true
		}
		if b.kind == markdownImageBlock && len(b.runs) > 0 && b.runs[0].bitmap != nil {
			sawImg = true
		}
		if strings.Contains(txt, "[11]") {
			sawBib = true
		}
		if b.footnote && strings.Contains(txt, "Identify applicable funding agency") {
			sawFootnote = true
		}
		for _, r := range b.runs {
			if r.math != nil && r.math.err == "" && r.math.svg != nil {
				sawInlineMath = true
			}
		}
	}
	if !sawTitle || !sawAbstract || !sawMath || !sawInlineMath || !sawTable || !sawImg || !sawBib || !sawFootnote {
		t.Fatalf("IEEE template missing rendered elements: title=%v abstract=%v math=%v inlineMath=%v table=%v img=%v bib=%v footnote=%v",
			sawTitle, sawAbstract, sawMath, sawInlineMath, sawTable, sawImg, sawBib, sawFootnote)
	}
}
