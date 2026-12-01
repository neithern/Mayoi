//go:build !darwin

package pdf

import (
	"errors"
	"image"
)

var errUnsupported = errors.New("PDF rendering is only supported on macOS")

// Supported reports whether native PDF rendering is available on this platform.
func Supported() bool { return false }

// PageSize is a PDF page's display dimensions in points (72 pt = 1 inch).
type PageSize struct {
	W, H float64
}

// Rect is a rectangle in display coordinates (top-left origin, in points).
type Rect struct {
	X, Y, W, H float64
}

// PageRects holds selection highlight rectangles on one page.
type PageRects struct {
	Page  int
	Rects []Rect
}

// Selection is a resolved PDF text selection.
type Selection struct {
	Text  string
	Pages []PageRects
}

// Document holds an opened PDF document.
type Document struct{}

// Open opens a PDF from raw bytes.
func Open(data []byte) (*Document, error) { return nil, errUnsupported }

// PageCount returns the number of pages in the document.
func (d *Document) PageCount() int { return 0 }

// Locked reports whether the document requires a password to view.
func (d *Document) Locked() bool { return false }

// PageSize returns the display size in points of page index (0-based).
func (d *Document) PageSize(index int) (PageSize, error) { return PageSize{}, errUnsupported }

// RenderPage rasterizes page index (0-based) into an RGBA image of size
// (width, height) pixels.
func (d *Document) RenderPage(index, width, height int) (*image.RGBA, error) {
	return nil, errUnsupported
}

// SelectRange selects text between two display points across pages.
func (d *Document) SelectRange(startPage int, startX, startY float64, endPage int, endX, endY float64) Selection {
	return Selection{}
}

// SelectWord selects the word at display point (x, y) on page.
func (d *Document) SelectWord(page int, x, y float64) Selection { return Selection{} }

// SelectLine selects the line at display point (x, y) on page.
func (d *Document) SelectLine(page int, x, y float64) Selection { return Selection{} }

// SelectAll selects all text in the document.
func (d *Document) SelectAll() Selection { return Selection{} }

// Close releases the underlying PDF document.
func (d *Document) Close() {}
