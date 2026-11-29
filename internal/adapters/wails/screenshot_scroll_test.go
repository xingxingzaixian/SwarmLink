package wails

import (
	"context"
	"sync"
	"testing"

	"github.com/swarmlink/swarmlink/internal/domain/ports"
)

type scrollCapturer struct {
	mu     sync.Mutex
	frames []ports.ScreenImage
}

func (s *scrollCapturer) Capture(context.Context, bool) (ports.ScreenImage, error) {
	return ports.ScreenImage{}, ports.ErrUnsupported
}
func (s *scrollCapturer) Displays() ([]ports.Display, error) {
	return []ports.Display{{
		Index: 0, Width: 10, Height: 10, ScaleFactor: 1,
		PhysicalWidth: 10, PhysicalHeight: 10,
	}}, nil
}
func (s *scrollCapturer) CaptureDisplay(context.Context, int, bool) (ports.ScreenImage, error) {
	return rgbaScroll(2, 4, 10), nil
}
func (s *scrollCapturer) ListWindows(context.Context) ([]ports.WindowInfo, error) {
	return nil, ports.ErrUnsupported
}
func (s *scrollCapturer) CaptureWindow(context.Context, string) (ports.ScreenImage, error) {
	return ports.ScreenImage{}, ports.ErrUnsupported
}
func (s *scrollCapturer) CaptureRegion(_ context.Context, _ int, _ ports.PhysRect) (ports.ScreenImage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.frames) == 0 {
		return ports.ScreenImage{}, ports.ErrUnsupported
	}
	f := s.frames[0]
	s.frames = s.frames[1:]
	return f, nil
}

func rgbaScroll(w, h int, fill byte) ports.ScreenImage {
	d := make([]byte, w*h*4)
	for i := 0; i < len(d); i += 4 {
		d[i] = fill
		d[i+1] = fill
		d[i+2] = fill
		d[i+3] = 255
	}
	return ports.ScreenImage{Width: w, Height: h, Data: d}
}

func overlappingScrollPair() (seed, next ports.ScreenImage) {
	seed = rgbaScroll(2, 4, 10)
	next = rgbaScroll(2, 4, 20)
	copy(next.Data[0:2*2*4], seed.Data[2*2*4:])
	return seed, next
}

func TestBeginScrollTickEndScroll(t *testing.T) {
	seed, next := overlappingScrollPair()
	cap := &scrollCapturer{frames: []ports.ScreenImage{seed, next}}
	host := &fakeOverlayHost{}
	svc := &ScreenshotService{d: Deps{Capturer: cap, Overlay: host}}
	svc.session = &overlaySession{
		images:   [][]byte{{0x00}},
		displays: []ports.Display{{Index: 0, ScaleFactor: 2, PhysicalWidth: 10, PhysicalHeight: 10}},
	}

	if err := svc.BeginScroll(0, 0, 0, 2, 4); err != nil {
		t.Fatalf("BeginScroll: %v", err)
	}
	if !host.clickThrough {
		t.Fatal("BeginScroll should enable click-through")
	}

	prev, err := svc.ScrollTick()
	if err != nil {
		t.Fatalf("ScrollTick: %v", err)
	}
	if prev.Status != "extended" {
		t.Fatalf("status=%s want extended", prev.Status)
	}
	if prev.Height != 6 {
		t.Fatalf("preview height=%d want 6", prev.Height)
	}

	out, err := svc.EndScroll()
	if err != nil {
		t.Fatalf("EndScroll: %v", err)
	}
	if out.Height != 6 || out.Width != 2 {
		t.Fatalf("end image %dx%d want 2x6", out.Width, out.Height)
	}
	if host.clickThrough {
		t.Fatal("EndScroll should disable click-through")
	}
	if svc.session.scroll != nil {
		t.Fatal("scroll session should be cleared")
	}
	if svc.session.displays[0].PhysicalHeight != 6 {
		t.Fatalf("display physH=%d want 6", svc.session.displays[0].PhysicalHeight)
	}
}

func TestScrollTickUnchanged(t *testing.T) {
	seed := rgbaScroll(2, 4, 10)
	cap := &scrollCapturer{frames: []ports.ScreenImage{seed, rgbaScroll(2, 4, 10)}}
	host := &fakeOverlayHost{}
	svc := &ScreenshotService{d: Deps{Capturer: cap, Overlay: host}}
	svc.session = &overlaySession{
		images:   [][]byte{{0x00}},
		displays: []ports.Display{{Index: 0, ScaleFactor: 1, PhysicalWidth: 10, PhysicalHeight: 10}},
	}
	if err := svc.BeginScroll(0, 0, 0, 2, 4); err != nil {
		t.Fatal(err)
	}
	prev, err := svc.ScrollTick()
	if err != nil {
		t.Fatal(err)
	}
	if prev.Status != "unchanged" {
		t.Fatalf("status=%s want unchanged", prev.Status)
	}
}

func TestCancelScrollKeepsImage(t *testing.T) {
	seed := rgbaScroll(2, 4, 10)
	cap := &scrollCapturer{frames: []ports.ScreenImage{seed}}
	host := &fakeOverlayHost{}
	svc := &ScreenshotService{d: Deps{Capturer: cap, Overlay: host}}
	orig := []byte{0xaa, 0xbb}
	svc.session = &overlaySession{
		images:   [][]byte{orig},
		displays: []ports.Display{{Index: 0, ScaleFactor: 1, PhysicalWidth: 10, PhysicalHeight: 10}},
	}
	if err := svc.BeginScroll(0, 0, 0, 2, 4); err != nil {
		t.Fatal(err)
	}
	if err := svc.CancelScroll(); err != nil {
		t.Fatal(err)
	}
	if host.clickThrough {
		t.Fatal("CancelScroll should disable click-through")
	}
	if svc.session.scroll != nil {
		t.Fatal("scroll should be nil")
	}
	if len(svc.session.images[0]) != 2 || svc.session.images[0][0] != 0xaa {
		t.Fatal("CancelScroll must not replace base image")
	}
}

func TestBeginScrollWithoutSession(t *testing.T) {
	svc := &ScreenshotService{d: Deps{Capturer: &scrollCapturer{}, Overlay: &fakeOverlayHost{}}}
	if err := svc.BeginScroll(0, 0, 0, 2, 4); err == nil {
		t.Fatal("expected error without session")
	}
}
