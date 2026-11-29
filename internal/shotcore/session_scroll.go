package shotcore

import (
	"context"
	"errors"
	"fmt"

	"github.com/swarmlink/swarmlink/internal/domain/ports"
)

// ScrollStatus 描述一次 Tick 的结果。
type ScrollStatus int

const (
	ScrollStatusExtended  ScrollStatus = iota // 拼进了新内容
	ScrollStatusUnchanged                     // 无新内容（到底或未滚）
)

// ScrollSession 编排「选区抓帧 + Stitcher」的滚动长截图会话。
type ScrollSession struct {
	cap          ports.ScreenCapturer
	displayIndex int
	rect         ports.PhysRect
	stitch       *Stitcher
	started      bool
}

// NewScrollSession 绑定抓屏端口与物理选区。
func NewScrollSession(cap ports.ScreenCapturer, displayIndex int, rect ports.PhysRect) *ScrollSession {
	return &ScrollSession{
		cap:          cap,
		displayIndex: displayIndex,
		rect:         rect,
		stitch:       NewStitcher(),
	}
}

// Start 用种子帧初始化拼接器。
func (s *ScrollSession) Start(seed ports.ScreenImage) error {
	if seed.Width == 0 || seed.Height == 0 {
		return fmt.Errorf("scroll session: empty seed")
	}
	s.stitch.Reset(seed)
	s.started = true
	return nil
}

// Tick 抓一帧并尝试拼入；返回预览图与状态。
func (s *ScrollSession) Tick(ctx context.Context) (ports.ScreenImage, ScrollStatus, error) {
	if !s.started {
		return ports.ScreenImage{}, 0, fmt.Errorf("scroll session: not started")
	}
	frame, err := s.cap.CaptureRegion(ctx, s.displayIndex, s.rect)
	if err != nil {
		return ports.ScreenImage{}, 0, err
	}
	prev, done, err := s.stitch.Ingest(frame)
	if err != nil {
		// 轻微动态（光标闪烁/进度条跳动）会让“完整重叠”判定失败，
		// 这里按「无新增」处理，避免把滚动模式直接打断。
		if errors.Is(err, ErrNoOverlap) {
			return s.stitch.Result(), ScrollStatusUnchanged, nil
		}
		return ports.ScreenImage{}, 0, err
	}
	if done {
		return prev, ScrollStatusUnchanged, nil
	}
	return prev, ScrollStatusExtended, nil
}

// Finish 返回最终拼接结果。
func (s *ScrollSession) Finish() (ports.ScreenImage, error) {
	if !s.started {
		return ports.ScreenImage{}, fmt.Errorf("scroll session: not started")
	}
	return s.stitch.Result(), nil
}
