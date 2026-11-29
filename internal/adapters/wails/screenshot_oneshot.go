package wails

import (
	"context"
	"fmt"

	"github.com/swarmlink/swarmlink/internal/domain/ports"
)

// BeginCaptureDisplay 一键截指定显示器：开覆盖层并把该屏选区预置为整屏。
//
// delaySec 语义与 BeginCapture 相同。displayIndex 越界返回错误。
func (s *ScreenshotService) BeginCaptureDisplay(mode string, displayIndex, delaySec int) (OverlaySessionDTO, error) {
	if s.d.Capturer == nil || s.d.Overlay == nil {
		return OverlaySessionDTO{}, fmt.Errorf("截屏功能不可用")
	}
	_ = s.closeOverlaySession()
	if delaySec < 0 {
		delaySec = 0
	}
	if delaySec > 0 {
		if err := s.waitCaptureDelay(delaySec); err != nil {
			return OverlaySessionDTO{}, err
		}
	}

	displays, err := s.d.Capturer.Displays()
	if err != nil {
		return OverlaySessionDTO{}, err
	}
	if displayIndex < 0 || displayIndex >= len(displays) {
		return OverlaySessionDTO{}, fmt.Errorf("显示器序号越界（要第 %d 块，共 %d 块）", displayIndex, len(displays))
	}

	dto, err := s.beginCaptureNow(mode)
	if err != nil {
		return OverlaySessionDTO{}, err
	}

	s.mu.Lock()
	if s.session != nil {
		s.session.presets = make([]*ports.PhysRect, len(s.session.displays))
		d := s.session.displays[displayIndex]
		s.session.presets[displayIndex] = &ports.PhysRect{
			X: 0, Y: 0, W: d.PhysicalWidth, H: d.PhysicalHeight,
		}
	}
	s.mu.Unlock()
	return dto, nil
}

// HoverWindow 返回鼠标所在物理像素点对应的窗口候选（用于悬停快速选窗）。
//
// 结果坐标是相对当前显示器的物理像素矩形；找不到时 Found=false。
func (s *ScreenshotService) HoverWindow(displayIndex, px, py int) (HoverWindowDTO, error) {
	if s.d.Capturer == nil {
		return HoverWindowDTO{}, fmt.Errorf("截屏功能不可用")
	}
	s.mu.Lock()
	if s.session == nil {
		s.mu.Unlock()
		return HoverWindowDTO{}, fmt.Errorf("截图会话已结束")
	}
	if displayIndex < 0 || displayIndex >= len(s.session.displays) {
		s.mu.Unlock()
		return HoverWindowDTO{}, fmt.Errorf("显示器序号越界")
	}
	displays := append([]ports.Display(nil), s.session.displays...)
	s.mu.Unlock()

	wins, err := s.d.Capturer.ListWindows(context.Background())
	if err != nil {
		return HoverWindowDTO{}, err
	}
	// 多窗口重叠时优先选面积更小的那层（通常是上层窗口），并优先焦点窗口。
	best := -1
	bestArea := 0
	bestFocused := false
	for i := range wins {
		dispIdx, local := mapWindowToDisplay(displays, wins[i].Phys)
		if dispIdx != displayIndex {
			continue
		}
		if px < local.X || px >= local.X+local.W || py < local.Y || py >= local.Y+local.H {
			continue
		}
		area := local.W * local.H
		focused := wins[i].Focused
		if best < 0 || (focused && !bestFocused) || (focused == bestFocused && area < bestArea) {
			best = i
			bestArea = area
			bestFocused = focused
		}
	}
	if best < 0 {
		return HoverWindowDTO{Found: false}, nil
	}
	_, local := mapWindowToDisplay(displays, wins[best].Phys)
	return HoverWindowDTO{
		Found: true,
		X:     local.X,
		Y:     local.Y,
		W:     local.W,
		H:     local.H,
	}, nil
}

// BeginCaptureFocusedWindow 一键截焦点窗口：整屏抓取后把选区预置为窗口物理矩形。
//
// 平台不支持 ListWindows 时返回 ErrUnsupported（Linux / 尚未实现的平台）。
func (s *ScreenshotService) BeginCaptureFocusedWindow(mode string, delaySec int) (OverlaySessionDTO, error) {
	if s.d.Capturer == nil || s.d.Overlay == nil {
		return OverlaySessionDTO{}, fmt.Errorf("截屏功能不可用")
	}

	wins, err := s.d.Capturer.ListWindows(context.Background())
	if err != nil {
		return OverlaySessionDTO{}, err
	}
	var focused *ports.WindowInfo
	for i := range wins {
		if wins[i].Focused {
			focused = &wins[i]
			break
		}
	}
	if focused == nil {
		return OverlaySessionDTO{}, fmt.Errorf("%w：没有找到焦点窗口", ports.ErrUnsupported)
	}
	if focused.Phys.W < 1 || focused.Phys.H < 1 {
		return OverlaySessionDTO{}, fmt.Errorf("焦点窗口尺寸无效")
	}

	_ = s.closeOverlaySession()
	if delaySec < 0 {
		delaySec = 0
	}
	if delaySec > 0 {
		if err := s.waitCaptureDelay(delaySec); err != nil {
			return OverlaySessionDTO{}, err
		}
	}

	dto, err := s.beginCaptureNow(mode)
	if err != nil {
		return OverlaySessionDTO{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.session == nil {
		return OverlaySessionDTO{}, fmt.Errorf("截图会话已结束")
	}
	dispIdx, local := mapWindowToDisplay(s.session.displays, focused.Phys)
	if dispIdx < 0 {
		return OverlaySessionDTO{}, fmt.Errorf("%w：焦点窗口不在任何已知显示器上", ports.ErrUnsupported)
	}
	s.session.presets = make([]*ports.PhysRect, len(s.session.displays))
	s.session.presets[dispIdx] = &local
	return dto, nil
}

// mapWindowToDisplay 把虚拟桌面物理坐标下的窗口矩形映射到某块显示器内的相对选区。
func mapWindowToDisplay(displays []ports.Display, win ports.PhysRect) (int, ports.PhysRect) {
	best := -1
	var local ports.PhysRect
	bestArea := 0
	for i, d := range displays {
		// 与显示器相交的区域（显示器坐标系）。
		left := max(win.X, d.PhysicalX)
		top := max(win.Y, d.PhysicalY)
		right := min(win.X+win.W, d.PhysicalX+d.PhysicalWidth)
		bottom := min(win.Y+win.H, d.PhysicalY+d.PhysicalHeight)
		if right <= left || bottom <= top {
			continue
		}
		area := (right - left) * (bottom - top)
		if area > bestArea {
			bestArea = area
			best = i
			local = ports.PhysRect{
				X: left - d.PhysicalX,
				Y: top - d.PhysicalY,
				W: right - left,
				H: bottom - top,
			}
		}
	}
	return best, local
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
