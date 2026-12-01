//go:build darwin

package pdf

import (
	"errors"
	"fmt"
	"image"
	"runtime"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

// PDFDisplayBox constants from PDFKit.
const (
	pdfDisplayBoxMediaBox int64 = 0
	pdfDisplayBoxCropBox  int64 = 1
)

// CoreGraphics bitmap and interpolation constants.
const (
	cgImageAlphaPremultipliedLast uint32 = 1
	cgBitmapByteOrder32Big        uint32 = 4 << 12
	cgInterpolationHigh           int32  = 3
)

type cgPoint struct {
	X, Y float64
}

type cgSize struct {
	W, H float64
}

type cgRect struct {
	Origin cgPoint
	Size   cgSize
}

var (
	initOnce sync.Once
	initErr  error

	clsNSData      objc.Class
	clsPDFDocument objc.Class

	selAlloc            objc.SEL
	selRelease          objc.SEL
	selDataWithBytesLen objc.SEL
	selInitWithData     objc.SEL
	selPageCount        objc.SEL
	selIsLocked         objc.SEL
	selPageAtIndex      objc.SEL
	selBoundsForBox     objc.SEL
	selRotation         objc.SEL
	selDrawWithBoxToCtx objc.SEL

	selSelFromPageToPage     objc.SEL
	selSelForWordAtPoint     objc.SEL
	selSelForLineAtPoint     objc.SEL
	selSelForEntireDocument  objc.SEL
	selSelectionsByLine      objc.SEL
	selPages                 objc.SEL
	selBoundsForPage         objc.SEL
	selIndexForPage          objc.SEL
	selString                objc.SEL
	selUTF8String            objc.SEL
	selLengthOfBytesEncoding objc.SEL
	selCount                 objc.SEL
	selObjectAtIndex         objc.SEL

	objcAutoreleasePoolPush func() uintptr
	objcAutoreleasePoolPop  func(uintptr)

	cgColorSpaceCreateDeviceRGB      func() uintptr
	cgColorSpaceRelease              func(uintptr)
	cgBitmapContextCreate            func(unsafe.Pointer, uintptr, uintptr, uintptr, uintptr, uintptr, uint32) uintptr
	cgContextRelease                 func(uintptr)
	cgContextSetRGBFillColor         func(uintptr, float64, float64, float64, float64)
	cgContextFillRect                func(uintptr, cgRect)
	cgContextScaleCTM                func(uintptr, float64, float64)
	cgContextSetInterpolationQuality func(uintptr, int32)
	cgContextSetShouldAntialias      func(uintptr, bool)
	cgContextSetShouldSmoothFonts    func(uintptr, bool)
)

func initPDFKit() error {
	initOnce.Do(func() {
		libObjc, err := purego.Dlopen("/usr/lib/libobjc.A.dylib", purego.RTLD_GLOBAL)
		if err != nil {
			initErr = fmt.Errorf("load libobjc: %w", err)
			return
		}
		if _, err := purego.Dlopen("/System/Library/Frameworks/Foundation.framework/Foundation", purego.RTLD_GLOBAL); err != nil {
			initErr = fmt.Errorf("load Foundation: %w", err)
			return
		}
		libCG, err := purego.Dlopen("/System/Library/Frameworks/CoreGraphics.framework/CoreGraphics", purego.RTLD_GLOBAL)
		if err != nil {
			initErr = fmt.Errorf("load CoreGraphics: %w", err)
			return
		}
		if _, err := purego.Dlopen("/System/Library/Frameworks/PDFKit.framework/PDFKit", purego.RTLD_GLOBAL); err != nil {
			initErr = fmt.Errorf("load PDFKit: %w", err)
			return
		}

		clsNSData = objc.GetClass("NSData")
		clsPDFDocument = objc.GetClass("PDFDocument")
		if clsNSData == 0 || clsPDFDocument == 0 {
			initErr = errors.New("PDFKit classes unavailable")
			return
		}

		selAlloc = objc.RegisterName("alloc")
		selRelease = objc.RegisterName("release")
		selDataWithBytesLen = objc.RegisterName("dataWithBytes:length:")
		selInitWithData = objc.RegisterName("initWithData:")
		selPageCount = objc.RegisterName("pageCount")
		selIsLocked = objc.RegisterName("isLocked")
		selPageAtIndex = objc.RegisterName("pageAtIndex:")
		selBoundsForBox = objc.RegisterName("boundsForBox:")
		selRotation = objc.RegisterName("rotation")
		selDrawWithBoxToCtx = objc.RegisterName("drawWithBox:toContext:")

		selSelFromPageToPage = objc.RegisterName("selectionFromPage:atPoint:toPage:atPoint:")
		selSelForWordAtPoint = objc.RegisterName("selectionForWordAtPoint:")
		selSelForLineAtPoint = objc.RegisterName("selectionForLineAtPoint:")
		selSelForEntireDocument = objc.RegisterName("selectionForEntireDocument")
		selSelectionsByLine = objc.RegisterName("selectionsByLine")
		selPages = objc.RegisterName("pages")
		selBoundsForPage = objc.RegisterName("boundsForPage:")
		selIndexForPage = objc.RegisterName("indexForPage:")
		selString = objc.RegisterName("string")
		selUTF8String = objc.RegisterName("UTF8String")
		selLengthOfBytesEncoding = objc.RegisterName("lengthOfBytesUsingEncoding:")
		selCount = objc.RegisterName("count")
		selObjectAtIndex = objc.RegisterName("objectAtIndex:")

		purego.RegisterLibFunc(&objcAutoreleasePoolPush, libObjc, "objc_autoreleasePoolPush")
		purego.RegisterLibFunc(&objcAutoreleasePoolPop, libObjc, "objc_autoreleasePoolPop")

		purego.RegisterLibFunc(&cgColorSpaceCreateDeviceRGB, libCG, "CGColorSpaceCreateDeviceRGB")
		purego.RegisterLibFunc(&cgColorSpaceRelease, libCG, "CGColorSpaceRelease")
		purego.RegisterLibFunc(&cgBitmapContextCreate, libCG, "CGBitmapContextCreate")
		purego.RegisterLibFunc(&cgContextRelease, libCG, "CGContextRelease")
		purego.RegisterLibFunc(&cgContextSetRGBFillColor, libCG, "CGContextSetRGBFillColor")
		purego.RegisterLibFunc(&cgContextFillRect, libCG, "CGContextFillRect")
		purego.RegisterLibFunc(&cgContextScaleCTM, libCG, "CGContextScaleCTM")
		purego.RegisterLibFunc(&cgContextSetInterpolationQuality, libCG, "CGContextSetInterpolationQuality")
		purego.RegisterLibFunc(&cgContextSetShouldAntialias, libCG, "CGContextSetShouldAntialias")
		purego.RegisterLibFunc(&cgContextSetShouldSmoothFonts, libCG, "CGContextSetShouldSmoothFonts")
	})
	return initErr
}

// Supported reports whether native PDF rendering is available on this platform.
func Supported() bool {
	return initPDFKit() == nil
}

// PageSize is a PDF page's display dimensions in points (72 pt = 1 inch),
// after applying page rotation.
type PageSize struct {
	W, H float64
}

// Rect is a rectangle in display coordinates (top-left origin, in points,
// after applying crop box and page rotation).
type Rect struct {
	X, Y, W, H float64
}

// PageRects holds selection highlight rectangles on one page.
type PageRects struct {
	Page  int
	Rects []Rect
}

// Selection is a resolved PDF text selection: its plain text and per-page
// highlight rectangles in display coordinates.
type Selection struct {
	Text  string
	Pages []PageRects
}

// Document holds an opened PDFKit PDFDocument. Methods are safe for
// concurrent use; call Close when done.
type Document struct {
	mu     sync.Mutex
	doc    objc.ID
	pages  int
	locked bool
	closed bool
}

// withAutoreleasePool runs fn on a locked OS thread inside a fresh Objective-C
// autorelease pool so push and pop always execute on the same thread.
func withAutoreleasePool(fn func()) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	pool := objcAutoreleasePoolPush()
	defer objcAutoreleasePoolPop(pool)
	fn()
}

// Open opens a PDF from raw bytes using macOS PDFKit.
func Open(data []byte) (*Document, error) {
	if err := initPDFKit(); err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return nil, errors.New("empty PDF file")
	}

	var (
		raw    objc.ID
		pages  int
		locked bool
		err    error
	)
	withAutoreleasePool(func() {
		nsData := objc.ID(clsNSData).Send(selDataWithBytesLen, unsafe.Pointer(&data[0]), uintptr(len(data)))
		runtime.KeepAlive(data)
		if nsData == 0 {
			err = errors.New("failed to allocate NSData")
			return
		}
		raw = objc.ID(clsPDFDocument).Send(selAlloc).Send(selInitWithData, nsData)
		if raw == 0 {
			err = errors.New("invalid or unsupported PDF")
			return
		}
		pages = int(objc.Send[uintptr](raw, selPageCount))
		locked = objc.Send[bool](raw, selIsLocked)
	})
	if err != nil {
		return nil, err
	}

	d := &Document{
		doc:    raw,
		pages:  pages,
		locked: locked,
	}
	runtime.SetFinalizer(d, (*Document).Close)
	return d, nil
}

// PageCount returns the number of pages in the document.
func (d *Document) PageCount() int {
	if d == nil {
		return 0
	}
	return d.pages
}

// Locked reports whether the document requires a password to view.
func (d *Document) Locked() bool {
	if d == nil {
		return false
	}
	return d.locked
}

// PageSize returns the display size in points of page index (0-based),
// accounting for page rotation.
func (d *Document) PageSize(index int) (PageSize, error) {
	if d == nil {
		return PageSize{}, errors.New("nil PDF document")
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed || d.doc == 0 {
		return PageSize{}, errors.New("PDF document closed")
	}
	if index < 0 || index >= d.pages {
		return PageSize{}, fmt.Errorf("page index %d out of range [0, %d)", index, d.pages)
	}

	var sz PageSize
	var err error
	withAutoreleasePool(func() {
		page := d.doc.Send(selPageAtIndex, uintptr(index))
		if page == 0 {
			err = fmt.Errorf("missing page %d", index)
			return
		}
		sz = pageDisplaySize(page)
	})
	return sz, err
}

func pageDisplaySize(page objc.ID) PageSize {
	box := objc.Send[cgRect](page, selBoundsForBox, pdfDisplayBoxCropBox)
	if box.Size.W <= 0 || box.Size.H <= 0 {
		box = objc.Send[cgRect](page, selBoundsForBox, pdfDisplayBoxMediaBox)
	}
	rot := int(objc.Send[int64](page, selRotation)) % 360
	if rot < 0 {
		rot += 360
	}
	if rot == 90 || rot == 270 {
		return PageSize{W: box.Size.H, H: box.Size.W}
	}
	return PageSize{W: box.Size.W, H: box.Size.H}
}

// RenderPage rasterizes page index (0-based) into an RGBA image of size
// (width, height) pixels on a white background, respecting the page's crop
// box and rotation.
func (d *Document) RenderPage(index, width, height int) (*image.RGBA, error) {
	if d == nil {
		return nil, errors.New("nil PDF document")
	}
	if width <= 0 || height <= 0 {
		return nil, fmt.Errorf("invalid render size %dx%d", width, height)
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed || d.doc == 0 {
		return nil, errors.New("PDF document closed")
	}
	if index < 0 || index >= d.pages {
		return nil, fmt.Errorf("page index %d out of range [0, %d)", index, d.pages)
	}

	// Allocate pixel buffer before locking OS thread for CoreGraphics/PDFKit.
	img := image.NewRGBA(image.Rect(0, 0, width, height))

	var err error
	withAutoreleasePool(func() {
		page := d.doc.Send(selPageAtIndex, uintptr(index))
		if page == 0 {
			err = fmt.Errorf("missing page %d", index)
			return
		}

		sz := pageDisplaySize(page)
		if sz.W <= 0 || sz.H <= 0 {
			err = fmt.Errorf("page %d has empty bounds", index)
			return
		}

		cs := cgColorSpaceCreateDeviceRGB()
		if cs == 0 {
			err = errors.New("failed to create RGB color space")
			return
		}
		defer cgColorSpaceRelease(cs)

		bitmapInfo := cgImageAlphaPremultipliedLast | cgBitmapByteOrder32Big
		ctx := cgBitmapContextCreate(
			unsafe.Pointer(&img.Pix[0]),
			uintptr(width),
			uintptr(height),
			8,
			uintptr(img.Stride),
			cs,
			bitmapInfo,
		)
		if ctx == 0 {
			err = errors.New("failed to create bitmap context")
			return
		}
		defer cgContextRelease(ctx)

		// Fill white page background.
		cgContextSetRGBFillColor(ctx, 1, 1, 1, 1)
		cgContextFillRect(ctx, cgRect{Size: cgSize{W: float64(width), H: float64(height)}})

		cgContextSetInterpolationQuality(ctx, cgInterpolationHigh)
		cgContextSetShouldAntialias(ctx, true)
		cgContextSetShouldSmoothFonts(ctx, true)

		// Scale from points to pixels, then let PDFPage draw its crop box with rotation.
		sx := float64(width) / sz.W
		sy := float64(height) / sz.H
		cgContextScaleCTM(ctx, sx, sy)
		page.Send(selDrawWithBoxToCtx, pdfDisplayBoxCropBox, ctx)
	})
	runtime.KeepAlive(img)
	if err != nil {
		return nil, err
	}
	return img, nil
}

const nsUTF8StringEncoding uintptr = 4

func nsStringToGo(s objc.ID) string {
	if s == 0 {
		return ""
	}
	n := objc.Send[uintptr](s, selLengthOfBytesEncoding, nsUTF8StringEncoding)
	if n == 0 {
		return ""
	}
	ptr := objc.Send[unsafe.Pointer](s, selUTF8String)
	if ptr == nil {
		return ""
	}
	return string(unsafe.Slice((*byte)(ptr), n))
}

func pageBoxAndRotation(page objc.ID) (cgRect, int) {
	box := objc.Send[cgRect](page, selBoundsForBox, pdfDisplayBoxCropBox)
	if box.Size.W <= 0 || box.Size.H <= 0 {
		box = objc.Send[cgRect](page, selBoundsForBox, pdfDisplayBoxMediaBox)
	}
	rot := int(objc.Send[int64](page, selRotation)) % 360
	if rot < 0 {
		rot += 360
	}
	return box, rot
}

// displayToPDF converts a display point (top-left origin, points) to a PDF
// page point (bottom-left origin, accounting for crop box and rotation).
func displayToPDF(dx, dy float64, box cgRect, rot int) cgPoint {
	bx, by, bw, bh := box.Origin.X, box.Origin.Y, box.Size.W, box.Size.H
	switch rot {
	case 90:
		return cgPoint{X: bx + dy, Y: by + dx}
	case 180:
		return cgPoint{X: bx + (bw - dx), Y: by + dy}
	case 270:
		return cgPoint{X: bx + (bw - dy), Y: by + (bh - dx)}
	default:
		return cgPoint{X: bx + dx, Y: by + (bh - dy)}
	}
}

// pdfToDisplay converts a PDF page point to a display point (top-left origin).
func pdfToDisplay(px, py float64, box cgRect, rot int) (float64, float64) {
	bx, by, bw, bh := box.Origin.X, box.Origin.Y, box.Size.W, box.Size.H
	switch rot {
	case 90:
		return py - by, px - bx
	case 180:
		return bw - (px - bx), py - by
	case 270:
		return bh - (py - by), bw - (px - bx)
	default:
		return px - bx, bh - (py - by)
	}
}

func pdfRectToDisplay(r cgRect, box cgRect, rot int) Rect {
	x1, y1 := pdfToDisplay(r.Origin.X, r.Origin.Y, box, rot)
	x2, y2 := pdfToDisplay(r.Origin.X+r.Size.W, r.Origin.Y+r.Size.H, box, rot)
	minX, maxX := min(x1, x2), max(x1, x2)
	minY, maxY := min(y1, y2), max(y1, y2)
	return Rect{X: minX, Y: minY, W: maxX - minX, H: maxY - minY}
}

func (d *Document) extractSelection(sel objc.ID) Selection {
	if sel == 0 {
		return Selection{}
	}
	text := nsStringToGo(sel.Send(selString))
	if text == "" {
		return Selection{}
	}

	byPage := map[int][]Rect{}
	var order []int

	lines := sel.Send(selSelectionsByLine)
	if lines != 0 {
		nLines := int(objc.Send[uintptr](lines, selCount))
		for i := range nLines {
			lineSel := lines.Send(selObjectAtIndex, uintptr(i))
			if lineSel == 0 {
				continue
			}
			pages := lineSel.Send(selPages)
			if pages == 0 {
				continue
			}
			nPages := int(objc.Send[uintptr](pages, selCount))
			for j := range nPages {
				pg := pages.Send(selObjectAtIndex, uintptr(j))
				if pg == 0 {
					continue
				}
				idx := int(objc.Send[uintptr](d.doc, selIndexForPage, pg))
				if idx < 0 || idx >= d.pages {
					continue
				}
				bounds := objc.Send[cgRect](lineSel, selBoundsForPage, pg)
				if bounds.Size.W <= 0 || bounds.Size.H <= 0 {
					continue
				}
				box, rot := pageBoxAndRotation(pg)
				dr := pdfRectToDisplay(bounds, box, rot)
				if _, seen := byPage[idx]; !seen {
					order = append(order, idx)
				}
				byPage[idx] = append(byPage[idx], dr)
			}
		}
	}

	out := Selection{Text: text, Pages: make([]PageRects, 0, len(order))}
	for _, idx := range order {
		out.Pages = append(out.Pages, PageRects{Page: idx, Rects: byPage[idx]})
	}
	return out
}

// SelectRange selects text between two display points across pages.
func (d *Document) SelectRange(startPage int, startX, startY float64, endPage int, endX, endY float64) Selection {
	if d == nil {
		return Selection{}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed || d.doc == 0 || startPage < 0 || startPage >= d.pages || endPage < 0 || endPage >= d.pages {
		return Selection{}
	}

	var out Selection
	withAutoreleasePool(func() {
		p1 := d.doc.Send(selPageAtIndex, uintptr(startPage))
		p2 := d.doc.Send(selPageAtIndex, uintptr(endPage))
		if p1 == 0 || p2 == 0 {
			return
		}
		box1, rot1 := pageBoxAndRotation(p1)
		box2, rot2 := pageBoxAndRotation(p2)
		pt1 := displayToPDF(startX, startY, box1, rot1)
		pt2 := displayToPDF(endX, endY, box2, rot2)
		sel := d.doc.Send(selSelFromPageToPage, p1, pt1, p2, pt2)
		out = d.extractSelection(sel)
	})
	return out
}

// SelectWord selects the word at display point (x, y) on page.
func (d *Document) SelectWord(page int, x, y float64) Selection {
	return d.selectAtPoint(page, x, y, selSelForWordAtPoint)
}

// SelectLine selects the line at display point (x, y) on page.
func (d *Document) SelectLine(page int, x, y float64) Selection {
	return d.selectAtPoint(page, x, y, selSelForLineAtPoint)
}

func (d *Document) selectAtPoint(page int, x, y float64, selCmd objc.SEL) Selection {
	if d == nil {
		return Selection{}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed || d.doc == 0 || page < 0 || page >= d.pages {
		return Selection{}
	}

	var out Selection
	withAutoreleasePool(func() {
		pg := d.doc.Send(selPageAtIndex, uintptr(page))
		if pg == 0 {
			return
		}
		box, rot := pageBoxAndRotation(pg)
		pt := displayToPDF(x, y, box, rot)
		sel := pg.Send(selCmd, pt)
		out = d.extractSelection(sel)
	})
	return out
}

// SelectAll selects all text in the document.
func (d *Document) SelectAll() Selection {
	if d == nil {
		return Selection{}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed || d.doc == 0 {
		return Selection{}
	}

	var out Selection
	withAutoreleasePool(func() {
		sel := d.doc.Send(selSelForEntireDocument)
		out = d.extractSelection(sel)
	})
	return out
}

// Close releases the underlying PDFDocument.
func (d *Document) Close() {
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return
	}
	d.closed = true
	if d.doc != 0 {
		withAutoreleasePool(func() {
			d.doc.Send(selRelease)
		})
		d.doc = 0
	}
	runtime.SetFinalizer(d, nil)
}
