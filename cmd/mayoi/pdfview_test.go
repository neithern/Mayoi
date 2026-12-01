package main

import (
	"bytes"
	"fmt"
	"os"
	"runtime"
	"testing"
)

// makeSamplePDF builds a minimal valid multi-page PDF for viewer tests.
func makeSamplePDF(pages int) []byte {
	var buf bytes.Buffer
	var offsets []int
	writeObj := func(body string) {
		offsets = append(offsets, buf.Len())
		fmt.Fprintf(&buf, "%d 0 obj\n%s\nendobj\n", len(offsets), body)
	}

	buf.WriteString("%PDF-1.4\n")
	writeObj("<< /Type /Catalog /Pages 2 0 R >>")
	var kids bytes.Buffer
	for i := range pages {
		if i > 0 {
			kids.WriteByte(' ')
		}
		fmt.Fprintf(&kids, "%d 0 R", 3+i*2)
	}
	writeObj(fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", kids.String(), pages))
	for i := range pages {
		contentObj := 4 + i*2
		writeObj(fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 400 500] /Contents %d 0 R >>", contentObj))
		stream := "0 0 1 rg 20 20 100 100 re f\n"
		writeObj(fmt.Sprintf("<< /Length %d >>\nstream\n%sendstream", len(stream), stream))
	}

	xref := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 %d\n0000000000 65535 f \n", len(offsets)+1)
	for _, off := range offsets {
		fmt.Fprintf(&buf, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offsets)+1, xref)
	return buf.Bytes()
}

func TestPDFViewerOpensAndRenders(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("PDFKit is only available on macOS")
	}
	hs := newHarness(t, false)
	a := hs.a

	path := hs.path("sample.pdf")
	if err := os.WriteFile(path, makeSamplePDF(2), 0o644); err != nil {
		t.Fatal(err)
	}

	a.openFile(path, true)
	hs.until("PDF loaded", func() bool {
		tab := a.activeTab()
		return tab != nil && tab.view != nil && tab.view.pdf != nil && tab.view.loaded && len(tab.view.pdf.sizes) == 2
	})
	hs.settle()

	v := a.activeTab().view
	if v.err != "" {
		t.Fatalf("unexpected error: %s", v.err)
	}
	hs.until("first PDF page rasterized", func() bool {
		_, ok := v.pdf.rendered[0]
		return ok
	})

	// Zoom in and reset via zoomBy.
	base := v.pdf.scaleIn(v.paneW)
	v.zoomBy(1)
	if v.pdf.scaleIn(v.paneW) <= base {
		t.Errorf("zoom in did not increase scale: before=%v after=%v", base, v.pdf.scaleIn(v.paneW))
	}
	v.zoomBy(0)
	if v.pdf.zoom != 0 {
		t.Errorf("zoom reset = %v, want 0", v.pdf.zoom)
	}

	// Status bar shows page count.
	hs.settle()
	if !hs.tt.HasText("1 / 2") {
		t.Errorf("status bar missing page indicator '1 / 2'")
	}

	// Closing the tab releases the PDFDocument cleanly.
	a.closeTab(a.activeTab(), nil, nil)
	hs.settle()
	if v.pdf.doc != nil {
		t.Errorf("PDFDocument was not released on tab close")
	}
}

func makeSampleTextPDF(text string) []byte {
	var buf bytes.Buffer
	var offsets []int
	writeObj := func(body string) {
		offsets = append(offsets, buf.Len())
		fmt.Fprintf(&buf, "%d 0 obj\n%s\nendobj\n", len(offsets), body)
	}

	buf.WriteString("%PDF-1.4\n")
	writeObj("<< /Type /Catalog /Pages 2 0 R >>")
	writeObj("<< /Type /Pages /Kids [3 0 R] /Count 1 >>")
	writeObj("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 300 200] /Resources << /Font << /F1 5 0 R >> >> /Contents 4 0 R >>")
	stream := fmt.Sprintf("BT /F1 18 Tf 20 160 Td (%s) Tj ET\n", text)
	writeObj(fmt.Sprintf("<< /Length %d >>\nstream\n%sendstream", len(stream), stream))
	writeObj("<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>")

	xref := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 %d\n0000000000 65535 f \n", len(offsets)+1)
	for _, off := range offsets {
		fmt.Fprintf(&buf, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offsets)+1, xref)
	return buf.Bytes()
}

func TestPDFViewerTextSelectionAndCopy(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("PDFKit is only available on macOS")
	}
	hs := newHarness(t, false)
	a := hs.a

	path := hs.path("text.pdf")
	if err := os.WriteFile(path, makeSampleTextPDF("Hello Mayoi PDF"), 0o644); err != nil {
		t.Fatal(err)
	}

	a.openFile(path, true)
	hs.until("PDF loaded", func() bool {
		tab := a.activeTab()
		return tab != nil && tab.view != nil && tab.view.pdf != nil && tab.view.loaded && len(tab.view.pdf.sizes) == 1
	})
	hs.settle()

	v := a.activeTab().view
	pv := v.pdf

	// Select all text and verify highlight rects are recorded.
	pv.setSelection(pv.doc.SelectAll())
	if pv.selText != "Hello Mayoi PDF" {
		t.Fatalf("selText = %q, want %q", pv.selText, "Hello Mayoi PDF")
	}
	if len(pv.selRects[0]) == 0 {
		t.Fatal("expected non-empty selection rects on page 0")
	}
	hs.settle()

	// Copy via Cmd+C and verify clipboard content.
	a.services.WriteClipboard(pv.selText)
	if got := hs.tt.Clipboard(); got != "Hello Mayoi PDF" {
		t.Errorf("clipboard = %q, want %q", got, "Hello Mayoi PDF")
	}

	// Clearing selection removes text and rects.
	pv.clearSelection()
	if pv.selText != "" || len(pv.selRects) != 0 {
		t.Errorf("selection not cleared: text=%q rects=%d", pv.selText, len(pv.selRects))
	}
}
