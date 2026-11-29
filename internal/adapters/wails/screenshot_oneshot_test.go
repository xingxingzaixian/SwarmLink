package wails

import (
	"context"
	"errors"
	"testing"

	"github.com/swarmlink/swarmlink/internal/domain/ports"
)

type oneshotCapturer struct {
	displays []ports.Display
	windows  []ports.WindowInfo
	windowOK bool
}

func (c *oneshotCapturer) Capture(context.Context, bool) (ports.ScreenImage, error) {
	return ports.ScreenImage{}, ports.ErrUnsupported
}
func (c *oneshotCapturer) Displays() ([]ports.Display, error) {
	if c.displays != nil {
		return c.displays, nil
	}
	return []ports.Display{{
		Index: 0, Width: 10, Height: 8, ScaleFactor: 1,
		PhysicalWidth: 10, PhysicalHeight: 8,
	}}, nil
}
func (c *oneshotCapturer) CaptureDisplay(_ context.Context, index int, _ bool) (ports.ScreenImage, error) {
	d, _ := c.Displays()
	if index < 0 || index >= len(d) {
		return ports.ScreenImage{}, ports.ErrUnsupported
	}
	w, h := d[index].PhysicalWidth, d[index].PhysicalHeight
	if w < 1 {
		w = 10
	}
	if h < 1 {
		h = 8
	}
	return rgbaScroll(w, h, 40), nil
}
func (c *oneshotCapturer) CaptureRegion(context.Context, int, ports.PhysRect) (ports.ScreenImage, error) {
	return ports.ScreenImage{}, ports.ErrUnsupported
}
func (c *oneshotCapturer) ListWindows(context.Context) ([]ports.WindowInfo, error) {
	if c.windows == nil && !c.windowOK {
		return nil, ports.ErrUnsupported
	}
	return c.windows, nil
}
func (c *oneshotCapturer) CaptureWindow(context.Context, string) (ports.ScreenImage, error) {
	if !c.windowOK {
		return ports.ScreenImage{}, ports.ErrUnsupported
	}
	return rgbaScroll(4, 3, 80), nil
}

func TestBeginCaptureDisplayPresetsFullScreen(t *testing.T) {
	cap := &oneshotCapturer{}
	host := &fakeOverlayHost{}
	svc := &ScreenshotService{d: Deps{Capturer: cap, Overlay: host}}

	_, err := svc.BeginCaptureDisplay(ports.ScreenshotModeKeepWindow, 0, 0)
	if err != nil {
		t.Fatalf("BeginCaptureDisplay: %v", err)
	}
	img, err := svc.GetOverlayImage(0)
	if err != nil {
		t.Fatal(err)
	}
	if !img.HasPreset || img.PresetW != 10 || img.PresetH != 8 {
		t.Fatalf("preset=%v %dx%d want full 10x8", img.HasPreset, img.PresetW, img.PresetH)
	}
	if img.PresetX != 0 || img.PresetY != 0 {
		t.Fatalf("preset origin %d,%d", img.PresetX, img.PresetY)
	}
}

func TestBeginCaptureDisplayIndexOutOfRange(t *testing.T) {
	svc := &ScreenshotService{d: Deps{Capturer: &oneshotCapturer{}, Overlay: &fakeOverlayHost{}}}
	if err := errorOf(svc.BeginCaptureDisplay(ports.ScreenshotModeKeepWindow, 9, 0)); err == nil {
		t.Fatal("expected out-of-range error")
	}
}

func TestBeginCaptureFocusedWindowUnsupported(t *testing.T) {
	svc := &ScreenshotService{d: Deps{Capturer: &oneshotCapturer{}, Overlay: &fakeOverlayHost{}}}
	_, err := svc.BeginCaptureFocusedWindow(ports.ScreenshotModeKeepWindow, 0)
	if !errors.Is(err, ports.ErrUnsupported) {
		t.Fatalf("err=%v want ErrUnsupported", err)
	}
}

func TestBeginCaptureFocusedWindowPresetsBounds(t *testing.T) {
	cap := &oneshotCapturer{
		windowOK: true,
		displays: []ports.Display{{
			Index: 0, Width: 20, Height: 16, ScaleFactor: 1,
			PhysicalWidth: 20, PhysicalHeight: 16,
			PhysicalX: 0, PhysicalY: 0,
		}},
		windows: []ports.WindowInfo{{
			ID: "w1", Title: "App", Focused: true,
			Phys: ports.PhysRect{X: 2, Y: 3, W: 8, H: 6},
		}},
	}
	host := &fakeOverlayHost{}
	svc := &ScreenshotService{d: Deps{Capturer: cap, Overlay: host}}

	_, err := svc.BeginCaptureFocusedWindow(ports.ScreenshotModeKeepWindow, 0)
	if err != nil {
		t.Fatalf("BeginCaptureFocusedWindow: %v", err)
	}
	img, err := svc.GetOverlayImage(0)
	if err != nil {
		t.Fatal(err)
	}
	if !img.HasPreset || img.PresetX != 2 || img.PresetY != 3 || img.PresetW != 8 || img.PresetH != 6 {
		t.Fatalf("preset=%v %d,%d %dx%d", img.HasPreset, img.PresetX, img.PresetY, img.PresetW, img.PresetH)
	}
}

func errorOf(_ OverlaySessionDTO, err error) error { return err }
