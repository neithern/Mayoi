package pdf

import (
	"bytes"
	"fmt"
	"runtime"
	"testing"
)

// makeTestPDF builds a minimal valid single-page PDF with a red square in
// the top-left quadrant (in PDF coordinates, y is bottom-up so top-left is
// x=[0,50], y=[150,200] on a 200x200 page).
func makeTestPDF(rotate int) []byte {
	var buf bytes.Buffer
	var offsets []int
	writeObj := func(body string) {
		offsets = append(offsets, buf.Len())
		fmt.Fprintf(&buf, "%d 0 obj\n%s\nendobj\n", len(offsets), body)
	}

	buf.WriteString("%PDF-1.4\n")
	writeObj("<< /Type /Catalog /Pages 2 0 R >>")
	writeObj("<< /Type /Pages /Kids [3 0 R] /Count 1 >>")
	rotStr := ""
	if rotate != 0 {
		rotStr = fmt.Sprintf(" /Rotate %d", rotate)
	}
	writeObj(fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 200]%s /Contents 4 0 R >>", rotStr))
	stream := "1 0 0 rg 0 150 50 50 re f\n"
	writeObj(fmt.Sprintf("<< /Length %d >>\nstream\n%sendstream", len(stream), stream))

	xref := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 %d\n0000000000 65535 f \n", len(offsets)+1)
	for _, off := range offsets {
		fmt.Fprintf(&buf, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offsets)+1, xref)
	return buf.Bytes()
}

func TestOpenAndRender(t *testing.T) {
	if runtime.GOOS != "darwin" {
		if Supported() {
			t.Fatal("Supported() should be false on non-darwin")
		}
		return
	}
	if !Supported() {
		t.Fatal("Supported() should be true on darwin")
	}

	doc, err := Open(makeTestPDF(0))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer doc.Close()

	if doc.PageCount() != 1 {
		t.Fatalf("PageCount = %d, want 1", doc.PageCount())
	}
	if doc.Locked() {
		t.Fatal("Locked = true, want false")
	}
	sz, err := doc.PageSize(0)
	if err != nil {
		t.Fatalf("PageSize: %v", err)
	}
	if sz.W != 200 || sz.H != 200 {
		t.Fatalf("PageSize = %+v, want 200x200", sz)
	}

	img, err := doc.RenderPage(0, 200, 200)
	if err != nil {
		t.Fatalf("RenderPage: %v", err)
	}

	// Top-left (25, 25) should be red (R>200, G<50, B<50).
	tl := img.RGBAAt(25, 25)
	if tl.R < 200 || tl.G > 50 || tl.B > 50 {
		t.Errorf("top-left pixel = %+v, want red", tl)
	}
	// Bottom-right (175, 175) should be white (R>240, G>240, B>240).
	br := img.RGBAAt(175, 175)
	if br.R < 240 || br.G < 240 || br.B < 240 {
		t.Errorf("bottom-right pixel = %+v, want white", br)
	}
}

func TestRotatedPage(t *testing.T) {
	if runtime.GOOS != "darwin" {
		return
	}
	// A 200x200 page rotated 90 deg clockwise moves the top-left red square to top-right.
	doc, err := Open(makeTestPDF(90))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer doc.Close()

	img, err := doc.RenderPage(0, 200, 200)
	if err != nil {
		t.Fatalf("RenderPage: %v", err)
	}
	tr := img.RGBAAt(175, 25)
	if tr.R < 200 || tr.G > 50 || tr.B > 50 {
		t.Errorf("rotated top-right pixel = %+v, want red", tr)
	}
}

func TestInvalidPDF(t *testing.T) {
	if runtime.GOOS != "darwin" {
		return
	}
	if _, err := Open([]byte("not a pdf")); err == nil {
		t.Fatal("expected error for invalid PDF")
	}
}

func makeTextPDF(text string) []byte {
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
	// Text baseline at PDF y=160 -> display y ≈ 40 (top-left origin).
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

func TestTextSelection(t *testing.T) {
	if runtime.GOOS != "darwin" {
		return
	}
	doc, err := Open(makeTextPDF("Hello PDFKit World"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer doc.Close()

	all := doc.SelectAll()
	if all.Text != "Hello PDFKit World" {
		t.Errorf("SelectAll.Text = %q, want %q", all.Text, "Hello PDFKit World")
	}
	if len(all.Pages) != 1 || all.Pages[0].Page != 0 || len(all.Pages[0].Rects) == 0 {
		t.Fatalf("SelectAll.Pages = %+v", all.Pages)
	}
	r := all.Pages[0].Rects[0]
	if r.W <= 0 || r.H <= 0 || r.Y < 10 || r.Y > 60 {
		t.Errorf("unexpected display rect: %+v", r)
	}

	// Select a word inside the line's display rectangle.
	word := doc.SelectWord(0, r.X+5, r.Y+r.H/2)
	if word.Text != "Hello" {
		t.Errorf("SelectWord.Text = %q, want %q", word.Text, "Hello")
	}

	// Select a line.
	line := doc.SelectLine(0, r.X+5, r.Y+r.H/2)
	if line.Text != "Hello PDFKit World" {
		t.Errorf("SelectLine.Text = %q, want %q", line.Text, "Hello PDFKit World")
	}

	// Drag-select across the full line.
	drag := doc.SelectRange(0, r.X, r.Y+r.H/2, 0, r.X+r.W, r.Y+r.H/2)
	if drag.Text != "Hello PDFKit World" {
		t.Errorf("SelectRange.Text = %q, want %q", drag.Text, "Hello PDFKit World")
	}
}
