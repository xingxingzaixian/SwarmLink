package shotcore

import (
	"sync"
	"time"

	"github.com/swarmlink/swarmlink/internal/domain/ports"
)

// DelayGate 在可注入时钟上延迟触发一次回调；Cancel / 再次 Start 会作废上一次等待。
type DelayGate struct {
	clk ports.Clock

	mu     sync.Mutex
	cancel chan struct{}
}

// NewDelayGate 使用给定时钟构造延时门闩。
func NewDelayGate(clk ports.Clock) *DelayGate {
	return &DelayGate{clk: clk}
}

// Start 在 d 之后调用一次 onFire。重复 Start 会取消上一次尚未触发的等待。
func (g *DelayGate) Start(d time.Duration, onFire func()) {
	g.mu.Lock()
	if g.cancel != nil {
		close(g.cancel)
	}
	cancel := make(chan struct{})
	g.cancel = cancel
	g.mu.Unlock()

	ch := g.clk.After(d)
	go func() {
		select {
		case <-ch:
			select {
			case <-cancel:
				return
			default:
				onFire()
			}
		case <-cancel:
			return
		}
	}()
}

// Cancel 取消尚未触发的延时；幂等。
func (g *DelayGate) Cancel() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.cancel != nil {
		close(g.cancel)
		g.cancel = nil
	}
}
