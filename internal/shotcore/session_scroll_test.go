package shotcore_test

import (
	"context"
	"sync"
	"testing"

	"github.com/swarmlink/swarmlink/internal/domain/ports"
	"github.com/swarmlink/swarmlink/internal/shotcore"
)

// stubCapturer 按队列返回 CaptureRegion 帧。
type stubCapturer struct {
	mu     sync.Mutex
	frames []ports.ScreenImage
	calls  int
}

func (s *stubCapturer) Capture(context.Context, bool) (ports.ScreenImage, error) {
	return ports.ScreenImage{}, ports.ErrUnsupported
}
func (s *stubCapturer) Displays() ([]ports.Display, error) { return nil, ports.ErrUnsupported }
func (s *stubCapturer) CaptureDisplay(context.Context, int, bool) (ports.ScreenImage, error) {
	return ports.ScreenImage{}, ports.ErrUnsupported
}
func (s *stubCapturer) ListWindows(context.Context) ([]ports.WindowInfo, error) {
	return nil, ports.ErrUnsupported
}
func (s *stubCapturer) CaptureWindow(context.Context, string) (ports.ScreenImage, error) {
	return ports.ScreenImage{}, ports.ErrUnsupported
}

func (s *stubCapturer) CaptureRegion(context.Context, int, ports.PhysRect) (ports.ScreenImage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	if len(s.frames) == 0 {
		return ports.ScreenImage{}, ports.ErrUnsupported
	}
	f := s.frames[0]
	s.frames = s.frames[1:]
	return f, nil
}

func overlappingPair() (seed, next ports.ScreenImage) {
	seed = rgba(2, 4, 10)
	next = rgba(2, 4, 20)
	copy(next.Data[0:2*2*4], seed.Data[2*2*4:])
	return seed, next
}

func TestScrollSessionIngestsTicks(t *testing.T) {
	seed, next := overlappingPair()
	cap := &stubCapturer{frames: []ports.ScreenImage{next}}
	sess := shotcore.NewScrollSession(cap, 0, ports.PhysRect{X: 0, Y: 0, W: 2, H: 4})
	if err := sess.Start(seed); err != nil {
		t.Fatal(err)
	}
	prev, status, err := sess.Tick(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if status != shotcore.ScrollStatusExtended {
		t.Fatalf("status=%v want Extended", status)
	}
	if prev.Height != 6 {
		t.Fatalf("preview height=%d want 6", prev.Height)
	}
	img, err := sess.Finish()
	if err != nil || img.Height != 6 {
		t.Fatalf("Finish: %v h=%d", err, img.Height)
	}
}

func TestScrollSessionIdenticalTickUnchanged(t *testing.T) {
	seed := rgba(2, 4, 10)
	cap := &stubCapturer{frames: []ports.ScreenImage{rgba(2, 4, 10)}}
	sess := shotcore.NewScrollSession(cap, 0, ports.PhysRect{X: 0, Y: 0, W: 2, H: 4})
	_ = sess.Start(seed)
	_, status, err := sess.Tick(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if status != shotcore.ScrollStatusUnchanged {
		t.Fatalf("status=%v want Unchanged", status)
	}
}

func TestScrollSessionNoOverlapTreatedAsUnchanged(t *testing.T) {
	seed := rgba(2, 4, 10)
	// 与 seed 完全无重叠（原实现会报 ErrNoOverlap）。
	cap := &stubCapturer{frames: []ports.ScreenImage{rgba(2, 4, 77)}}
	sess := shotcore.NewScrollSession(cap, 0, ports.PhysRect{X: 0, Y: 0, W: 2, H: 4})
	_ = sess.Start(seed)
	prev, status, err := sess.Tick(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if status != shotcore.ScrollStatusUnchanged {
		t.Fatalf("status=%v want Unchanged", status)
	}
	if prev.Height != seed.Height || prev.Width != seed.Width {
		t.Fatalf("preview %dx%d want %dx%d", prev.Width, prev.Height, seed.Width, seed.Height)
	}
}
