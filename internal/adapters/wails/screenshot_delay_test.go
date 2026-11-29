package wails

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/swarmlink/swarmlink/internal/domain/ports"
	"github.com/swarmlink/swarmlink/internal/infra/clock"
)

type delayCapturer struct {
	captureCalls atomic.Int32
}

func (d *delayCapturer) Capture(context.Context, bool) (ports.ScreenImage, error) {
	return ports.ScreenImage{}, ports.ErrUnsupported
}
func (d *delayCapturer) Displays() ([]ports.Display, error) {
	return []ports.Display{{
		Index: 0, Width: 10, Height: 10, ScaleFactor: 1,
		PhysicalWidth: 10, PhysicalHeight: 10,
	}}, nil
}
func (d *delayCapturer) CaptureDisplay(context.Context, int, bool) (ports.ScreenImage, error) {
	d.captureCalls.Add(1)
	// 1x1 红像素
	return ports.ScreenImage{Width: 1, Height: 1, Data: []byte{255, 0, 0, 255}}, nil
}
func (d *delayCapturer) CaptureRegion(context.Context, int, ports.PhysRect) (ports.ScreenImage, error) {
	return ports.ScreenImage{}, ports.ErrUnsupported
}
func (d *delayCapturer) ListWindows(context.Context) ([]ports.WindowInfo, error) {
	return nil, ports.ErrUnsupported
}
func (d *delayCapturer) CaptureWindow(context.Context, string) (ports.ScreenImage, error) {
	return ports.ScreenImage{}, ports.ErrUnsupported
}

func TestBeginCaptureDelayWaitsBeforeCapture(t *testing.T) {
	clk := clock.NewFake(time.Unix(0, 0))
	cap := &delayCapturer{}
	host := &fakeOverlayHost{}
	svc := &ScreenshotService{d: Deps{Capturer: cap, Overlay: host, Clock: clk}}

	done := make(chan error, 1)
	go func() {
		_, err := svc.BeginCapture(ports.ScreenshotModeKeepWindow, 5)
		done <- err
	}()

	time.Sleep(30 * time.Millisecond)
	if cap.captureCalls.Load() != 0 {
		t.Fatal("must not capture before delay elapses")
	}

	clk.Advance(5 * time.Second)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("BeginCapture: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("BeginCapture did not finish after delay")
	}
	if cap.captureCalls.Load() < 1 {
		t.Fatal("expected capture after delay")
	}
}

func TestBeginCaptureDelayCancel(t *testing.T) {
	clk := clock.NewFake(time.Unix(0, 0))
	cap := &delayCapturer{}
	host := &fakeOverlayHost{}
	svc := &ScreenshotService{d: Deps{Capturer: cap, Overlay: host, Clock: clk}}

	done := make(chan error, 1)
	go func() {
		_, err := svc.BeginCapture(ports.ScreenshotModeKeepWindow, 5)
		done <- err
	}()
	time.Sleep(20 * time.Millisecond)
	_ = svc.CancelOverlay()
	clk.Advance(5 * time.Second)
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected cancel error")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("BeginCapture did not return after cancel")
	}
	if cap.captureCalls.Load() != 0 {
		t.Fatal("cancelled delay must not capture")
	}
}
