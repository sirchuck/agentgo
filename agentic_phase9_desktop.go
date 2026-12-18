package main

// Phase 9 extends the Phase 7 coordinate protocol with a physical-pixel
// monitor map, explicit screenshot viewports and read-only window evidence.
// The desktop input executor remains the sole authority on dispatch.
import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/draw"
	"image/png"
	"strings"
)

const phase9MaxDimension = 16384
const phase9MaxPixels = 32 * 1024 * 1024
const phase9MaxPNG = 10 << 20

type phase9Monitor struct {
	ID           int    `json:"id"`
	Device       string `json:"device"`
	Left         int    `json:"left"`
	Top          int    `json:"top"`
	Width        int    `json:"width"`
	Height       int    `json:"height"`
	Primary      bool   `json:"primary"`
	ScalePercent int    `json:"scale_percent,omitempty"`
}

type phase9Viewport struct {
	Monitor     int  `json:"monitor,omitempty"`
	Left        int  `json:"left"`
	Top         int  `json:"top"`
	Width       int  `json:"width"`
	Height      int  `json:"height"`
	Zoom        int  `json:"zoom"`
	ImageWidth  int  `json:"image_width"`
	ImageHeight int  `json:"image_height"`
	Grid        bool `json:"grid"`
}

type phase9Window struct {
	// Opaque observation only, never accepted as an executable handle.
	Handle     string `json:"handle"`
	PID        uint32 `json:"pid"`
	Executable string `json:"executable,omitempty"`
	Thread     uint32 `json:"thread"`
	Title      string `json:"title,omitempty"`
	Class      string `json:"class,omitempty"`
	Left       int    `json:"left"`
	Top        int    `json:"top"`
	Width      int    `json:"width"`
	Height     int    `json:"height"`
	Hung       bool   `json:"unresponsive"`
	Minimized  bool   `json:"minimized"`
}

type phase9AccessibleElement struct {
	Name         string  `json:"name,omitempty"`
	ControlType  string  `json:"control_type"`
	AutomationID string  `json:"automation_id,omitempty"`
	Enabled      bool    `json:"enabled"`
	Focused      bool    `json:"focused"`
	Left         float64 `json:"left"`
	Top          float64 `json:"top"`
	Width        float64 `json:"width"`
	Height       float64 `json:"height"`
}

type phase9PriorTarget struct {
	Window        phase9Window `json:"window"`
	Status        string       `json:"status"`
	ProcessStatus string       `json:"process_status,omitempty"`
}

type phase9Evidence struct {
	PriorTarget         *phase9PriorTarget        `json:"prior_target,omitempty"`
	Foreground          *phase9Window             `json:"foreground,omitempty"`
	Target              *phase9Window             `json:"target,omitempty"`
	Hit                 *phase9Window             `json:"hit,omitempty"`
	DragTarget          *phase9Window             `json:"drag_target,omitempty"`
	DragHit             *phase9Window             `json:"drag_hit,omitempty"`
	Windows             []phase9Window            `json:"visible_windows,omitempty"`
	Accessibility       []phase9AccessibleElement `json:"accessibility,omitempty"`
	AccessibilityStatus string                    `json:"accessibility_status,omitempty"`
}

func phase9MonitorRect(g phase7ScreenLayout, id int) (image.Rectangle, error) {
	if id == 0 {
		return image.Rect(g.Left, g.Top, g.Left+g.Width, g.Top+g.Height), nil
	}
	for _, m := range g.Monitors {
		if m.ID == id {
			return image.Rect(m.Left, m.Top, m.Left+m.Width, m.Top+m.Height), nil
		}
	}
	return image.Rectangle{}, fmt.Errorf("monitor %d not present in current layout", id)
}
func phase9OnDisplay(g phase7ScreenLayout, x, y int) bool {
	if len(g.Monitors) == 0 {
		return image.Pt(x, y).In(image.Rect(g.Left, g.Top, g.Left+g.Width, g.Top+g.Height))
	}
	for _, m := range g.Monitors {
		if image.Pt(x, y).In(image.Rect(m.Left, m.Top, m.Left+m.Width, m.Top+m.Height)) {
			return true
		}
	}
	return false
}
func phase9ImageSizeOK(w, h int) bool {
	return w > 0 && h > 0 && w <= phase9MaxDimension && h <= phase9MaxDimension && int64(w)*int64(h) <= phase9MaxPixels
}
func phase9View(g phase7ScreenLayout, step phase7DesktopInstruction) (phase9Viewport, error) {
	r, err := phase9MonitorRect(g, step.Monitor)
	if err != nil {
		return phase9Viewport{}, err
	}
	zoom := step.Zoom
	if zoom == 0 {
		zoom = 1
	}
	if zoom < 1 || zoom > 4 {
		return phase9Viewport{}, errors.New("screenshot zoom must be 1–4")
	}
	if step.RegionWidth != 0 || step.RegionHeight != 0 {
		if step.Coordinates != "pixels" || step.RegionWidth < 1 || step.RegionHeight < 1 || step.RegionWidth > phase9MaxDimension || step.RegionHeight > phase9MaxDimension {
			return phase9Viewport{}, errors.New("screenshot region requires positive pixel dimensions")
		}
		x, y := step.X, step.Y
		// Bound inputs before arithmetic to avoid overflow from hostile JSON.
		if x < -100000 || x > 100000 || y < -100000 || y > 100000 {
			return phase9Viewport{}, errors.New("screenshot region origin out of range")
		}
		if step.Monitor != 0 {
			x += r.Min.X
			y += r.Min.Y
		}
		region := image.Rect(x, y, x+step.RegionWidth, y+step.RegionHeight)
		if !region.In(r) {
			return phase9Viewport{}, errors.New("screenshot region outside selected monitor/virtual desktop")
		}
		r = region
	}
	if !phase9ImageSizeOK(r.Dx(), r.Dy()) || !phase9ImageSizeOK(r.Dx()*zoom, r.Dy()*zoom) {
		return phase9Viewport{}, errors.New("screenshot exceeds bounded image size; request a smaller monitor/region or zoom")
	}
	return phase9Viewport{Monitor: step.Monitor, Left: r.Min.X, Top: r.Min.Y, Width: r.Dx(), Height: r.Dy(), Zoom: zoom, ImageWidth: r.Dx() * zoom, ImageHeight: r.Dy() * zoom, Grid: !step.PlainScreenshot}, nil
}
func phase9FullView(g phase7ScreenLayout) (phase9Viewport, error) {
	return phase9View(g, phase7DesktopInstruction{Coordinates: "pixels"})
}

var phase9ErrPNGTooLarge = errors.New("desktop PNG exceeds 10 MB; request a smaller viewport")

type phase9PNGWriter struct {
	ctx context.Context
	bytes.Buffer
}

func (w *phase9PNGWriter) Write(p []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	if len(p) > phase9MaxPNG-w.Len() {
		return 0, phase9ErrPNGTooLarge
	}
	return w.Buffer.Write(p)
}
func phase9EncodePNG(ctx context.Context, img image.Image) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Fast encoding first; retry compression only if the previous result
	// exceeded the existing attachment limit. Memory and context stay bounded.
	for _, level := range []png.CompressionLevel{png.BestSpeed, png.DefaultCompression} {
		out := phase9PNGWriter{ctx: ctx}
		err := (&png.Encoder{CompressionLevel: level}).Encode(&out, img)
		if err == nil {
			if e := ctx.Err(); e != nil {
				return nil, e
			}
			return out.Bytes(), nil
		}
		if !errors.Is(err, phase9ErrPNGTooLarge) {
			return nil, err
		}
	}
	return nil, phase9ErrPNGTooLarge
}
func phase9PrepareScreenshot(ctx context.Context, raw []byte, v phase9Viewport) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(raw) > phase9MaxPNG {
		return nil, phase9ErrPNGTooLarge
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(raw))
	if err != nil || cfg.Width != v.Width || cfg.Height != v.Height || !phase9ImageSizeOK(cfg.Width, cfg.Height) {
		return nil, errors.New("captured screenshot does not match physical viewport")
	}
	if v.Zoom < 1 || v.Zoom > 4 || v.ImageWidth != v.Width*v.Zoom || v.ImageHeight != v.Height*v.Zoom || !phase9ImageSizeOK(v.ImageWidth, v.ImageHeight) {
		return nil, errors.New("invalid screenshot zoom dimensions")
	}
	if v.Zoom == 1 && !v.Grid {
		return raw, nil
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	dst := image.NewRGBA(image.Rect(0, 0, v.ImageWidth, v.ImageHeight))
	if v.Zoom == 1 {
		draw.Draw(dst, dst.Bounds(), img, img.Bounds().Min, draw.Src)
	} else {
		// Nearest neighbour preserves exact source pixels; no invented detail.
		src := image.NewRGBA(image.Rect(0, 0, v.Width, v.Height))
		draw.Draw(src, src.Bounds(), img, img.Bounds().Min, draw.Src)
		for y := 0; y < v.Height; y++ {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			dstRow := dst.Pix[y*v.Zoom*dst.Stride:]
			srcRow := src.Pix[y*src.Stride:]
			for x := 0; x < v.Width; x++ {
				for j := 0; j < v.Zoom; j++ {
					off := (x*v.Zoom + j) * 4
					copy(dstRow[off:off+4], srcRow[x*4:x*4+4])
				}
			}
			for j := 1; j < v.Zoom; j++ {
				copy(dstRow[j*dst.Stride:(j+1)*dst.Stride], dstRow[:dst.Stride])
			}
		}
	}
	if v.Grid {
		phase9DrawGrid(dst)
	}
	return phase9EncodePNG(ctx, dst)
}
func phase9DrawGrid(rgba *image.RGBA) {
	// Keep the original yellow 0–1000 ten-division grid semantics.
	b := rgba.Bounds()
	for n := 1; n < 10; n++ {
		x := b.Min.X + b.Dx()*n/10
		y := b.Min.Y + b.Dy()*n/10
		for yy := b.Min.Y; yy < b.Max.Y; yy++ {
			i := rgba.PixOffset(x, yy)
			copy(rgba.Pix[i:i+4], []byte{255, 220, 40, 255})
		}
		for xx := b.Min.X; xx < b.Max.X; xx++ {
			i := rgba.PixOffset(xx, y)
			copy(rgba.Pix[i:i+4], []byte{255, 220, 40, 255})
		}
	}
}

var phase9ErrReplan = errors.New("desktop window evidence requires replanning")
var phase9ErrApproval = errors.New("Windows security prompt requires direct human intervention")

func phase9SecurityWindow(w *phase9Window) bool {
	if w == nil {
		return false
	}
	switch strings.ToLower(w.Executable) {
	case "consent.exe", "credentialuibroker.exe", "logonui.exe":
		return true
	}
	return strings.EqualFold(w.Class, "ConsentUX")
}
func phase9CheckSecurity(ev phase9Evidence) error {
	for _, w := range []*phase9Window{ev.Foreground, ev.Target, ev.Hit, ev.DragTarget, ev.DragHit} {
		if phase9SecurityWindow(w) {
			return phase9ErrApproval
		}
	}
	return nil
}

func phase9Replan(message string) error { return fmt.Errorf("%w: %s", phase9ErrReplan, message) }
func phase9SameWindow(a, b *phase9Window) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Handle == b.Handle && a.PID == b.PID && a.Thread == b.Thread && a.Title == b.Title && a.Class == b.Class && a.Left == b.Left && a.Top == b.Top && a.Width == b.Width && a.Height == b.Height && !b.Hung && a.Minimized == b.Minimized
}
func phase9CompareEvidence(before, now phase9Evidence, step phase7DesktopInstruction) error {
	if err := phase9CheckSecurity(now); err != nil {
		return err
	}
	if !phase9SameWindow(before.Foreground, now.Foreground) {
		return phase9Replan("foreground window changed, closed, moved, or became unresponsive since review; obtain a fresh plan")
	}
	if !phase9SameWindow(before.Target, now.Target) || !phase9SameWindow(before.Hit, now.Hit) || !phase9SameWindow(before.DragTarget, now.DragTarget) || !phase9SameWindow(before.DragHit, now.DragHit) {
		return phase9Replan("target window/control changed or stopped responding since review; do not replay input")
	}
	return phase9RequireTarget(now, step)
}
func phase9RequireTarget(ev phase9Evidence, step phase7DesktopInstruction) error {
	if err := phase9CheckSecurity(ev); err != nil {
		return err
	}
	if step.Instruction == "window" {
		if ev.Target == nil || ev.Target.Hung {
			return phase9Replan("requested window is missing or unresponsive")
		}
		return nil
	}
	switch step.Instruction {
	case "click", "rclick", "dclick", "hold", "drag", "scroll", "kb", "type":
		if ev.Foreground == nil || ev.Foreground.Hung {
			return phase9Replan("foreground application unavailable or unresponsive")
		}
		if ev.Target == nil || ev.Target.Hung || ev.Target.Minimized {
			return phase9Replan("target application unavailable, minimized or unresponsive")
		}
		if step.Instruction == "drag" && (ev.DragTarget == nil || ev.DragTarget.Hung || ev.DragTarget.Minimized) {
			return phase9Replan("drag destination application unavailable")
		}
		if step.WindowTitle != "" && !strings.EqualFold(strings.TrimSpace(step.WindowTitle), strings.TrimSpace(ev.Target.Title)) {
			return phase9Replan(fmt.Sprintf("expected target window %q, found %q; fresh observation required", step.WindowTitle, ev.Target.Title))
		}
	}
	return nil
}
func phase9IsGuarded(step phase7DesktopInstruction) bool {
	switch step.Instruction {
	case "click", "rclick", "dclick", "hold", "drag", "scroll", "kb", "type", "window":
		return true
	}
	return false
}

type phase9InputGuardKey struct{}
type phase9InputGuard func(context.Context, bool) error

func phase9CheckDispatch(ctx context.Context, subsequent bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if check, ok := ctx.Value(phase9InputGuardKey{}).(phase9InputGuard); ok {
		return check(ctx, subsequent)
	}
	// Production dispatch always provides this for guarded inputs.
	return errors.New("guarded input lacks verified window evidence")
}
func phase9CompareContinuation(before, now phase9Evidence, step phase7DesktopInstruction) error {
	// During a multi-rune typing operation a document title may legitimately
	// change (unsaved marker); retain exact handle/process/control/bounds.
	if step.Instruction == "type" {
		strip := func(w *phase9Window) *phase9Window {
			if w == nil {
				return nil
			}
			c := *w
			c.Title = ""
			return &c
		}
		before.Foreground = strip(before.Foreground)
		now.Foreground = strip(now.Foreground)
		before.Target = strip(before.Target)
		now.Target = strip(now.Target)
		before.Hit = strip(before.Hit)
		now.Hit = strip(now.Hit)
		step.WindowTitle = ""
	}
	// A first click may activate the reviewed target window. A new popup or
	// a different window is never an allowed transition before click two.
	if step.Instruction == "dclick" && phase9SameWindow(before.Target, now.Foreground) {
		before.Foreground = before.Target
	}
	return phase9CompareEvidence(before, now, step)
}

// Screenshots and metadata must describe the same foreground window, even
// when it is unresponsive (AFTER may legitimately report a hung application).
func phase9ConfirmObservation(before, after phase9Evidence) error {
	if err := phase9CheckSecurity(after); err != nil {
		return err
	}
	a, b := before.Foreground, after.Foreground
	if a == nil && b == nil {
		return nil
	}
	if a == nil || b == nil || a.Handle != b.Handle || a.PID != b.PID || a.Thread != b.Thread || a.Title != b.Title || a.Class != b.Class || a.Left != b.Left || a.Top != b.Top || a.Width != b.Width || a.Height != b.Height || a.Minimized != b.Minimized || a.Hung != b.Hung {
		return phase9Replan("foreground changed during screenshot/inspection; fresh desktop observation required")
	}
	return nil
}
