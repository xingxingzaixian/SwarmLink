package shotcore_test

import (
	"bytes"
	"errors"
	"testing"

	"github.com/swarmlink/swarmlink/internal/domain/ports"
	"github.com/swarmlink/swarmlink/internal/shotcore"
)

func rgba(w, h int, fill byte) ports.ScreenImage {
	d := make([]byte, w*h*4)
	for i := 0; i < len(d); i += 4 {
		d[i] = fill
		d[i+1] = fill
		d[i+2] = fill
		d[i+3] = 255
	}
	return ports.ScreenImage{Width: w, Height: h, Data: d}
}

// 两帧：高 4、宽 2；第二帧相对第一帧下移 2 行且重叠 2 行内容一致。
func TestStitcherVerticalOverlapExtendsHeight(t *testing.T) {
	s := shotcore.NewStitcher()
	seed := rgba(2, 4, 10)
	s.Reset(seed)

	// frame: 顶部 2 行与 seed 底部 2 行同色 10，底部 2 行新色 20
	frame := rgba(2, 4, 20)
	copy(frame.Data[0:2*2*4], seed.Data[2*2*4:]) // 重叠区 = seed 底部 2 行

	prev, done, err := s.Ingest(frame)
	if err != nil {
		t.Fatalf("Ingest: %v", err)
	}
	if done {
		t.Fatal("不应在首帧增量后 done")
	}
	out := s.Result()
	if out.Height != 6 { // 4 + (4-2)
		t.Fatalf("height=%d want 6", out.Height)
	}
	if out.Width != 2 {
		t.Fatalf("width=%d want 2", out.Width)
	}
	if prev.Width != 2 || prev.Height != 6 {
		t.Fatalf("preview=%dx%d want 2x6", prev.Width, prev.Height)
	}
}

func TestStitcherIdenticalFrameDone(t *testing.T) {
	s := shotcore.NewStitcher()
	seed := rgba(2, 4, 10)
	s.Reset(seed)

	_, done, err := s.Ingest(rgba(2, 4, 10))
	if err != nil {
		t.Fatalf("Ingest: %v", err)
	}
	if !done {
		t.Fatal("identical frame should be done (no new content)")
	}
	if s.Result().Height != 4 {
		t.Fatalf("height must stay 4, got %d", s.Result().Height)
	}
}

func TestStitcherNoOverlapError(t *testing.T) {
	s := shotcore.NewStitcher()
	s.Reset(rgba(2, 4, 10))

	_, _, err := s.Ingest(rgba(2, 4, 99))
	if !errors.Is(err, shotcore.ErrNoOverlap) {
		t.Fatalf("err=%v want ErrNoOverlap", err)
	}
}

func TestStitcherRejectsWidthMismatch(t *testing.T) {
	s := shotcore.NewStitcher()
	s.Reset(rgba(2, 4, 10))

	_, _, err := s.Ingest(rgba(3, 4, 10))
	if err == nil {
		t.Fatal("expected width mismatch error")
	}
}

func TestStitcherEnforcesMaxHeight(t *testing.T) {
	s := shotcore.NewStitcher()
	// seed 接近上限：用很小宽度，高度 = MaxStitchHeightPx - 1
	const w = 1
	h := shotcore.MaxStitchHeightPx - 1
	seed := ports.ScreenImage{
		Width:  w,
		Height: h,
		Data:   bytes.Repeat([]byte{1, 1, 1, 255}, w*h),
	}
	s.Reset(seed)

	// 新帧：重叠 0 不行；做 1 行重叠 + 2 行新内容 → 高度会超过 Max
	frameH := 3
	frame := ports.ScreenImage{
		Width:  w,
		Height: frameH,
		Data:   make([]byte, w*frameH*4),
	}
	// 第 0 行 = seed 最后一行（overlap=1），其余两行新色
	copy(frame.Data[0:4], seed.Data[(h-1)*4:])
	frame.Data[4], frame.Data[5], frame.Data[6], frame.Data[7] = 2, 2, 2, 255
	frame.Data[8], frame.Data[9], frame.Data[10], frame.Data[11] = 3, 3, 3, 255

	_, _, err := s.Ingest(frame)
	if !errors.Is(err, shotcore.ErrTooLarge) {
		t.Fatalf("err=%v want ErrTooLarge", err)
	}
}
