package main

import (
	"fmt"
	"math"
	"path/filepath"
	"strings"

	"github.com/egoist/mygo/ui"

	"mayoi/internal/bg"
	"mayoi/internal/pdf"
	"mayoi/locales"
)

// isPDFPath reports whether path has a .pdf extension.
func isPDFPath(path string) bool {
	return strings.EqualFold(filepath.Ext(path), ".pdf")
}

// isPDF reports whether path is a PDF file that this platform can render.
func isPDF(path string) bool {
	return pdf.Supported() && isPDFPath(path)
}

const (
	pdfPadX           = 24
	pdfPadY           = 20
	pdfPageGap        = 14
	maxPDFCachedPages = 24
	maxPDFSide        = 4096
	pdfMinZoom        = 0.25
	pdfMaxZoom        = 5.0
	pdfRenderScale    = 2.0 // Retina 2x pixel density
)

type pdfPageBitmap struct {
	bm  *ui.Bitmap
	pxW int
	pxH int
	seq uint64
}

// pdfView holds the state of an opened PDF document in a viewer tab.
type pdfView struct {
	doc       *pdf.Document
	sizes     []pdf.PageSize
	maxW      float64 // widest page in points, for uniform fit-to-width scaling
	list      ui.ListState
	scroll    ui.ScrollState
	zoom      float32 // 0 = fit-to-width; >0 = scale relative to 1 pt = 1 DIP
	current   int     // 1-based page number currently at the top of the viewport
	rendered  map[int]pdfPageBitmap
	rendering map[int]int // page index -> target pxW in flight
	seq       uint64
	gen       uint64

	// Text selection state.
	selText    string
	selRects   map[int][]pdf.Rect // page index -> display rects in PDF points
	dragging   bool
	anchorPage int
	anchorX    float64 // display points on anchorPage
	anchorY    float64
	// pageRects tracks each visible page box's rect relative to v.pane.
	pageRects map[int]ui.Rect
}

func newPDFView() *pdfView {
	return &pdfView{
		rendered:  map[int]pdfPageBitmap{},
		rendering: map[int]int{},
		selRects:  map[int][]pdf.Rect{},
		pageRects: map[int]ui.Rect{},
	}
}

func newPDFViewer(path string) *viewer {
	return &viewer{path: path, pdf: newPDFView()}
}

func (pv *pdfView) close() {
	pv.gen++
	if pv.doc != nil {
		pv.doc.Close()
		pv.doc = nil
	}
	pv.clearSelection()
	clear(pv.rendered)
	clear(pv.rendering)
	clear(pv.pageRects)
}

func (pv *pdfView) clearSelection() {
	pv.selText = ""
	pv.dragging = false
	clear(pv.selRects)
}

func (pv *pdfView) setSelection(sel pdf.Selection) {
	pv.selText = sel.Text
	clear(pv.selRects)
	for _, pr := range sel.Pages {
		if len(pr.Rects) > 0 {
			pv.selRects[pr.Page] = pr.Rects
		}
	}
}

// hitPage maps a pane-local pointer position (x, y) to a page index and
// display-point coordinates. When nearest is true (during drag), it clamps to
// the closest visible page so dragging across page gaps stays smooth.
func (pv *pdfView) hitPage(x, y, scale float32, nearest bool) (page int, px, py float64, ok bool) {
	if scale <= 0 || len(pv.pageRects) == 0 {
		return 0, 0, 0, false
	}
	bestPage := -1
	bestDist := float32(math.MaxFloat32)
	var bestRect ui.Rect
	for idx, r := range pv.pageRects {
		if x >= r.X && x <= r.X+r.W && y >= r.Y && y <= r.Y+r.H {
			return idx, float64(x-r.X) / float64(scale), float64(y-r.Y) / float64(scale), true
		}
		if !nearest {
			continue
		}
		dx := max(float32(0), max(r.X-x, x-(r.X+r.W)))
		dy := max(float32(0), max(r.Y-y, y-(r.Y+r.H)))
		d := dy*1000 + dx // prefer vertical proximity across stacked pages
		if d < bestDist {
			bestDist = d
			bestPage = idx
			bestRect = r
		}
	}
	if bestPage < 0 {
		return 0, 0, 0, false
	}
	cx := clamp(x-bestRect.X, 0, bestRect.W)
	cy := clamp(y-bestRect.Y, 0, bestRect.H)
	return bestPage, float64(cx) / float64(scale), float64(cy) / float64(scale), true
}

// scaleIn returns the display scale (DIPs per PDF point) for a pane of width w.
func (pv *pdfView) scaleIn(w float32) float32 {
	if pv.zoom > 0 {
		return pv.zoom
	}
	if pv.maxW <= 0 || w <= 0 {
		return 1
	}
	avail := max(float32(120), w-2*pdfPadX)
	return clamp(avail/float32(pv.maxW), pdfMinZoom, 2.0)
}

func (pv *pdfView) zoomBy(step int, paneW float32) {
	if step == 0 {
		pv.zoom = 0
		return
	}
	now := pv.scaleIn(paneW)
	next := now
	if step > 0 {
		for _, s := range zoomSteps {
			if s > now*1.001 && s <= pdfMaxZoom {
				next = s
				break
			}
		}
	} else {
		for i := len(zoomSteps) - 1; i >= 0; i-- {
			if zoomSteps[i] < now*0.999 && zoomSteps[i] >= pdfMinZoom {
				next = zoomSteps[i]
				break
			}
		}
	}
	pv.zoom = clamp(next, pdfMinZoom, pdfMaxZoom)
}

func (pv *pdfView) zoomPercent(paneW float32) string {
	return fmt.Sprintf("%d%%", int(math.Round(float64(pv.scaleIn(paneW)*100))))
}

// loadPDF reads and opens the PDF file on a background goroutine.
func (a *app) loadPDF(v *viewer) {
	v.loading++
	n, path := v.loading, v.path
	bg.Go(func() {
		defer recoverCrash()
		data, err := readImage(path)
		if err != nil {
			a.post(func() {
				if v.loading != n {
					return
				}
				v.loaded, v.err = true, err.Error()
			})
			return
		}
		doc, err := pdf.Open(data)
		if err != nil {
			a.post(func() {
				if v.loading != n {
					return
				}
				v.loaded, v.err = true, err.Error()
			})
			return
		}
		if doc.Locked() {
			doc.Close()
			a.post(func() {
				if v.loading != n {
					return
				}
				v.loaded, v.err = true, "PDF is password-protected"
			})
			return
		}
		count := doc.PageCount()
		if count == 0 {
			doc.Close()
			a.post(func() {
				if v.loading != n {
					return
				}
				v.loaded, v.err = true, "PDF has no pages"
			})
			return
		}
		sizes := make([]pdf.PageSize, count)
		var maxW float64
		for i := range count {
			sz, err := doc.PageSize(i)
			if err != nil || sz.W <= 0 || sz.H <= 0 {
				sz = pdf.PageSize{W: 612, H: 792} // US Letter fallback
			}
			sizes[i] = sz
			if sz.W > maxW {
				maxW = sz.W
			}
		}
		a.post(func() {
			if v.loading != n || v.pdf == nil {
				doc.Close()
				return
			}
			pv := v.pdf
			if pv.doc != nil {
				pv.doc.Close()
			}
			pv.gen++
			pv.doc = doc
			pv.sizes = sizes
			pv.maxW = maxW
			if pv.current <= 0 || pv.current > count {
				pv.current = 1
			}
			clear(pv.rendered)
			clear(pv.rendering)
			pv.clearSelection()
			v.size = int64(len(data))
			v.loaded = true
			v.err = ""
		})
	})
}

func (a *app) requestPDFPage(v *viewer, index, pxW, pxH int) {
	pv := v.pdf
	if pv == nil || pv.doc == nil {
		return
	}
	if cur, ok := pv.rendering[index]; ok && cur == pxW {
		return
	}
	pv.rendering[index] = pxW
	doc, gen := pv.doc, pv.gen
	bg.Go(func() {
		defer recoverCrash()
		img, err := doc.RenderPage(index, pxW, pxH)
		var bm *ui.Bitmap
		if err == nil && img != nil {
			bm = ui.NewBitmap(img)
		}
		a.post(func() {
			if v.pdf != pv || pv.gen != gen {
				return
			}
			if pv.rendering[index] == pxW {
				delete(pv.rendering, index)
			}
			if bm == nil {
				return
			}
			pv.seq++
			pv.rendered[index] = pdfPageBitmap{bm: bm, pxW: pxW, pxH: pxH, seq: pv.seq}
			pv.evictOldPages()
		})
	})
}

func (pv *pdfView) evictOldPages() {
	for len(pv.rendered) > maxPDFCachedPages {
		oldestIdx := -1
		var oldestSeq uint64
		for idx, entry := range pv.rendered {
			if oldestIdx < 0 || entry.seq < oldestSeq {
				oldestIdx = idx
				oldestSeq = entry.seq
			}
		}
		if oldestIdx < 0 {
			break
		}
		delete(pv.rendered, oldestIdx)
	}
}

// pdfView renders the multi-page PDF document inside a virtualized scrollable list.
func (a *app) pdfView(c *ui.Context, v *viewer, name string) {
	pv, p := v.pdf, a.pal
	b := v.pane.Bounds(c)
	v.paneW, v.paneH = b.W, b.H
	label := locales.PreviewLabel(name)

	if v.loaded && (pv.doc == nil || len(pv.sizes) == 0) {
		msg := locales.CannotShow(name)
		if v.err != "" {
			msg = locales.CannotShowWhy(name, v.err)
		}
		ui.Column(c.Key("pdf-err")).Bind(&v.pane).Fill().Center().Background(p.editor).Padding(24).Label(label).Children(func() {
			ui.Icon(c, iconFileText).FontSize(32).TextColor(p.faint)
			ui.Text(c, msg).FontSize(13).TextColor(p.muted).TextAlign(ui.Center).Margin(12, 0, 0, 0).MaxWidth(420)
		})
		return
	}

	if !v.loaded {
		ui.Column(c.Key("pdf-loading")).Bind(&v.pane).Fill().Center().Background(p.editor).Label(label)
		return
	}

	scale := pv.scaleIn(b.W)
	firstVisible := -1
	clear(pv.pageRects)

	list := ui.List(c.Key("pdf"), &pv.list, len(pv.sizes)).
		Bind(&v.pane).
		TrackScroll(&pv.scroll).
		Fill().
		Background(p.editor).
		Focusable().
		FocusRing(false).
		Label(label).
		Padding(pdfPadY, pdfPadX, pdfPadY, pdfPadX)

	list.ContextMenu(func(m *ui.Menu) {
		if m.Item(locales.CmdEditCopy()).Disabled(pv.selText == "").Shortcut(ui.Cmd, ui.KeyC).Chosen() {
			a.services.WriteClipboard(pv.selText)
		}
		if m.Item(locales.CmdEditSelectAll()).Shortcut(ui.Cmd, ui.KeyA).Chosen() {
			pv.setSelection(pv.doc.SelectAll())
		}
	})

	a.takeKeys(list, placeViewer, func(ev ui.InputEvent) bool {
		switch ev.Kind {
		case ui.InputKeyDown:
			switch {
			case ev.Key == ui.KeyC && ev.Mods == ui.Cmd:
				if pv.selText != "" {
					a.services.WriteClipboard(pv.selText)
					return true
				}
			case ev.Key == ui.KeyA && ev.Mods == ui.Cmd:
				pv.setSelection(pv.doc.SelectAll())
				return true
			case ev.Key == ui.KeyEscape && ev.Mods == 0:
				if pv.selText != "" {
					pv.clearSelection()
					return true
				}
			}
		case ui.InputZoom:
			pv.zoom = clamp(pv.scaleIn(v.paneW)*ev.Scale, pdfMinZoom, pdfMaxZoom)
			return true
		case ui.InputScroll:
			if ev.Mods&(ui.Cmd|ui.Ctrl) != 0 && !ev.Momentum {
				by := ev.DY
				if !ev.Precise {
					by *= 8
				}
				pv.zoom = clamp(pv.scaleIn(v.paneW)*float32(math.Exp(float64(-by)/200)), pdfMinZoom, pdfMaxZoom)
				return true
			}
		case ui.InputPointerDown:
			v.pane.Focus()
			if ev.Button != 0 {
				return false
			}
			page, px, py, ok := pv.hitPage(ev.X, ev.Y, scale, false)
			if !ok {
				pv.clearSelection()
				return false
			}
			switch {
			case ev.Clicks >= 3:
				pv.dragging = false
				pv.setSelection(pv.doc.SelectLine(page, px, py))
			case ev.Clicks == 2:
				pv.dragging = false
				pv.setSelection(pv.doc.SelectWord(page, px, py))
			default:
				pv.clearSelection()
				pv.dragging = true
				pv.anchorPage = page
				pv.anchorX = px
				pv.anchorY = py
			}
			return true
		case ui.InputPointerMove:
			if pv.dragging && ev.Button == 0 {
				if page, px, py, ok := pv.hitPage(ev.X, ev.Y, scale, true); ok {
					pv.setSelection(pv.doc.SelectRange(pv.anchorPage, pv.anchorX, pv.anchorY, page, px, py))
				}
				return true
			}
		case ui.InputPointerUp:
			if pv.dragging {
				pv.dragging = false
				return true
			}
		}
		return false
	})

	selColor := p.accent.Alpha(0.28)
	list.Rows(func(row ui.ListRow) {
		i := row.Index
		if firstVisible < 0 || i < firstVisible {
			firstVisible = i
		}
		sz := pv.sizes[i]
		dispW := float32(sz.W) * scale
		dispH := float32(sz.H) * scale

		pxW := int(math.Round(float64(dispW * pdfRenderScale)))
		pxH := int(math.Round(float64(dispH * pdfRenderScale)))
		if side := max(pxW, pxH); side > maxPDFSide {
			f := float64(maxPDFSide) / float64(side)
			pxW = max(1, int(math.Round(float64(pxW)*f)))
			pxH = max(1, int(math.Round(float64(pxH)*f)))
		}
		pxW, pxH = max(1, pxW), max(1, pxH)

		entry, cached := pv.rendered[i]
		if cached {
			pv.seq++
			entry.seq = pv.seq
			pv.rendered[i] = entry
		}
		if !cached || absInt(entry.pxW-pxW) > 2 || absInt(entry.pxH-pxH) > 2 {
			a.requestPDFPage(v, i, pxW, pxH)
		}

		bm := entry.bm
		rects := pv.selRects[i]
		gapBottom := float32(pdfPageGap)
		if i == len(pv.sizes)-1 {
			gapBottom = 0
		}
		rc := row.Context
		ui.Row(rc).WidthPercent(100).Justify(ui.Center).Padding(0, 0, gapBottom, 0).Children(func() {
			ui.Box(rc).Width(dispW).Height(dispH).Cursor(ui.CursorText).Draw(func(pt *ui.Painter, r ui.Rect) {
				pv.pageRects[i] = ui.Rect{X: r.X - b.X, Y: r.Y - b.Y, W: r.W, H: r.H}
				pt.Shadow(r, 0, 2, 6, 16, 0, p.shadow)
				pt.Fill(r, ui.Color{R: 255, G: 255, B: 255, A: 255}, 0)
				if bm != nil {
					pt.Image(bm, r, ui.FillBox)
				}
				for _, sr := range rects {
					pt.Fill(ui.Rect{
						X: r.X + float32(sr.X)*scale,
						Y: r.Y + float32(sr.Y)*scale,
						W: float32(sr.W) * scale,
						H: float32(sr.H) * scale,
					}, selColor, 2)
				}
				pt.Stroke(ui.Rect{X: r.X - 0.5, Y: r.Y - 0.5, W: r.W + 1, H: r.H + 1}, p.border, 0, 1)
			})
		})
	})

	if firstVisible >= 0 {
		pv.current = firstVisible + 1
	}
}

func absInt(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

// pdfStatus renders the status bar items for an opened PDF: page position,
// file size, and zoom percentage.
func (a *app) pdfStatus(v *viewer, item func(key, label, tip string, icon *ui.SVG, fn func())) {
	pv := v.pdf
	if pv == nil || len(pv.sizes) == 0 {
		return
	}
	cur := min(max(pv.current, 1), len(pv.sizes))
	item("pages", fmt.Sprintf("%d / %d", cur, len(pv.sizes)), "", nil, nil)
	if v.size > 0 {
		item("size", sizeText(v.size), "", nil, nil)
	}
	item("zoom", pv.zoomPercent(v.paneW), a.withKey(locales.FitToView(), "image.zoomReset"), nil, func() { pv.zoomBy(0, v.paneW) })
}
