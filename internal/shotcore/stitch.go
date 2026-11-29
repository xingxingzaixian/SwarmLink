package shotcore

import (
	"bytes"
	"errors"
	"fmt"

	"github.com/swarmlink/swarmlink/internal/domain/ports"
)

const (
	// MaxStitchHeightPx 是单次滚动长图允许的最大高度（物理像素）。
	MaxStitchHeightPx = 32768
	// MaxStitchRGBABytes 是拼接结果 RGBA 原始字节上限，防止 OOM。
	MaxStitchRGBABytes = 64 << 20
)

var (
	// ErrNoOverlap 表示新帧与当前结果底部找不到重叠行（无法竖直拼接）。
	ErrNoOverlap = errors.New("scroll stitch: no vertical overlap")
	// ErrTooLarge 表示追加后会超过高度或内存上限。
	ErrTooLarge = errors.New("scroll stitch: result would exceed size limit")
)

// Stitcher 把竖直向下滚动产生的帧拼成一张长图。
//
// 只支持同宽、竖直向下；不做水平滚、不做缩放。
type Stitcher struct {
	img ports.ScreenImage
}

// NewStitcher 返回空拼接器；调用 Reset 后再 Ingest。
func NewStitcher() *Stitcher { return &Stitcher{} }

// Reset 用种子帧清空并初始化拼接状态。
func (s *Stitcher) Reset(seed ports.ScreenImage) {
	s.img = cloneImage(seed)
}

// Result 返回当前拼接结果的拷贝。
func (s *Stitcher) Result() ports.ScreenImage { return cloneImage(s.img) }

// Ingest 假定只做竖直向下滚动：在 frame 中寻找与当前图像底部的最大重叠行数，
// 然后追加非重叠后缀。
//
//   - 整帧与底部完全重合（overlap == frame.Height）→ done=true，不追加
//   - 重叠为 0 → ErrNoOverlap
//   - 宽度不同 → error
func (s *Stitcher) Ingest(frame ports.ScreenImage) (preview ports.ScreenImage, done bool, err error) {
	if s.img.Width == 0 || s.img.Height == 0 || len(s.img.Data) == 0 {
		return ports.ScreenImage{}, false, fmt.Errorf("scroll stitch: not reset")
	}
	if frame.Width != s.img.Width {
		return ports.ScreenImage{}, false, fmt.Errorf("scroll stitch: width mismatch %d vs %d", frame.Width, s.img.Width)
	}
	if frame.Height <= 0 || frame.Width <= 0 || len(frame.Data) != frame.Width*frame.Height*4 {
		return ports.ScreenImage{}, false, fmt.Errorf("scroll stitch: invalid frame")
	}

	overlap := maxVerticalOverlap(s.img, frame)
	if overlap == 0 {
		return ports.ScreenImage{}, false, ErrNoOverlap
	}
	if overlap == frame.Height {
		return cloneImage(s.img), true, nil
	}

	addRows := frame.Height - overlap
	newH := s.img.Height + addRows
	if newH > MaxStitchHeightPx {
		return ports.ScreenImage{}, false, fmt.Errorf("%w: height %d", ErrTooLarge, newH)
	}
	newBytes := newH * s.img.Width * 4
	if newBytes > MaxStitchRGBABytes {
		return ports.ScreenImage{}, false, fmt.Errorf("%w: bytes %d", ErrTooLarge, newBytes)
	}

	out := make([]byte, newBytes)
	copy(out, s.img.Data)
	suffix := frame.Data[overlap*frame.Width*4:]
	copy(out[len(s.img.Data):], suffix)
	s.img = ports.ScreenImage{Width: s.img.Width, Height: newH, Data: out}
	return cloneImage(s.img), false, nil
}

// maxVerticalOverlap 返回 frame 顶部与 img 底部能对齐的最大行数。
// 自 overlap=min(h1,h2) 向下试到 1；0 表示没有重叠。
func maxVerticalOverlap(img, frame ports.ScreenImage) int {
	max := img.Height
	if frame.Height < max {
		max = frame.Height
	}
	stride := img.Width * 4
	for o := max; o >= 1; o-- {
		imgOff := (img.Height - o) * stride
		frameOff := 0
		n := o * stride
		if bytes.Equal(img.Data[imgOff:imgOff+n], frame.Data[frameOff:frameOff+n]) {
			return o
		}
	}
	return 0
}

func cloneImage(img ports.ScreenImage) ports.ScreenImage {
	if len(img.Data) == 0 {
		return ports.ScreenImage{Width: img.Width, Height: img.Height}
	}
	d := make([]byte, len(img.Data))
	copy(d, img.Data)
	return ports.ScreenImage{Width: img.Width, Height: img.Height, Data: d}
}
