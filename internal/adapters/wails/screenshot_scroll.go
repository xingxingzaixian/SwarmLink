package wails

import (
	"context"
	"encoding/base64"
	"fmt"

	"github.com/swarmlink/swarmlink/internal/domain/ports"
	"github.com/swarmlink/swarmlink/internal/shotcore"
)

// ScrollPreviewDTO 是一次滚动 Tick 的预览。
type ScrollPreviewDTO struct {
	MIME       string `json:"mime"`
	Width      int    `json:"width"`
	Height     int    `json:"height"`
	DataBase64 string `json:"dataBase64"`
	Status     string `json:"status"` // "extended" | "unchanged"
}

// BeginScroll 在当前截图会话上进入选区滚动模式。
//
// rect 为该显示器上的物理像素选区。不支持 CaptureRegion 时返回 ErrUnsupported。
// 成功后覆盖层进入鼠标穿透，滚轮落到下层窗口。
func (s *ScreenshotService) BeginScroll(displayIndex, x, y, w, h int) error {
	if s.d.Capturer == nil {
		return fmt.Errorf("截屏功能不可用")
	}
	s.mu.Lock()
	if s.session == nil {
		s.mu.Unlock()
		return fmt.Errorf("没有进行中的截图会话")
	}
	if displayIndex < 0 || displayIndex >= len(s.session.displays) {
		s.mu.Unlock()
		return fmt.Errorf("显示器序号越界")
	}
	if w < 1 || h < 1 {
		s.mu.Unlock()
		return fmt.Errorf("滚动选区无效")
	}
	rect := ports.PhysRect{X: x, Y: y, W: w, H: h}
	cap := s.d.Capturer
	s.mu.Unlock()

	seed, err := cap.CaptureRegion(context.Background(), displayIndex, rect)
	if err != nil {
		return err
	}
	sess := shotcore.NewScrollSession(cap, displayIndex, rect)
	if err := sess.Start(seed); err != nil {
		return err
	}

	s.mu.Lock()
	if s.session == nil {
		s.mu.Unlock()
		return fmt.Errorf("没有进行中的截图会话")
	}
	s.session.scroll = sess
	s.session.scrollDisplay = displayIndex
	s.mu.Unlock()

	if s.d.Overlay != nil {
		_ = s.d.Overlay.SetOverlayClickThrough(true)
	}
	return nil
}

// ScrollTick 抓一帧并尝试拼入；返回当前预览。
func (s *ScreenshotService) ScrollTick() (ScrollPreviewDTO, error) {
	s.mu.Lock()
	if s.session == nil || s.session.scroll == nil {
		s.mu.Unlock()
		return ScrollPreviewDTO{}, fmt.Errorf("不在滚动模式中")
	}
	scroll := s.session.scroll
	s.mu.Unlock()

	prev, status, err := scroll.Tick(context.Background())
	if err != nil {
		return ScrollPreviewDTO{}, err
	}
	raw, err := encodeScreenshot(prev)
	if err != nil {
		return ScrollPreviewDTO{}, err
	}
	st := "extended"
	if status == shotcore.ScrollStatusUnchanged {
		st = "unchanged"
	}
	return ScrollPreviewDTO{
		MIME:       "image/jpeg",
		Width:      prev.Width,
		Height:     prev.Height,
		DataBase64: base64.StdEncoding.EncodeToString(raw),
		Status:     st,
	}, nil
}

// EndScroll 结束滚动，把拼好的长图写回当前会话该屏底图，供后续标注/出口。
func (s *ScreenshotService) EndScroll() (OverlayImageDTO, error) {
	s.mu.Lock()
	if s.session == nil || s.session.scroll == nil {
		s.mu.Unlock()
		return OverlayImageDTO{}, fmt.Errorf("不在滚动模式中")
	}
	scroll := s.session.scroll
	idx := s.session.scrollDisplay
	s.mu.Unlock()

	img, err := scroll.Finish()
	if err != nil {
		return OverlayImageDTO{}, err
	}
	raw, err := encodeScreenshot(img)
	if err != nil {
		return OverlayImageDTO{}, err
	}

	s.mu.Lock()
	if s.session == nil || idx < 0 || idx >= len(s.session.images) {
		s.mu.Unlock()
		return OverlayImageDTO{}, fmt.Errorf("滚动显示器无效")
	}
	s.session.images[idx] = raw
	d := s.session.displays[idx]
	d.PhysicalWidth = img.Width
	d.PhysicalHeight = img.Height
	s.session.displays[idx] = d
	s.session.scroll = nil
	scale := d.ScaleFactor
	s.mu.Unlock()

	if s.d.Overlay != nil {
		_ = s.d.Overlay.SetOverlayClickThrough(false)
	}

	return OverlayImageDTO{
		MIME:        "image/jpeg",
		Width:       img.Width,
		Height:      img.Height,
		ScaleFactor: scale,
		DataBase64:  base64.StdEncoding.EncodeToString(raw),
	}, nil
}

// CancelScroll 放弃滚动模式，保留进入前的底图。
func (s *ScreenshotService) CancelScroll() error {
	s.mu.Lock()
	if s.session != nil {
		s.session.scroll = nil
	}
	s.mu.Unlock()
	if s.d.Overlay != nil {
		_ = s.d.Overlay.SetOverlayClickThrough(false)
	}
	return nil
}
