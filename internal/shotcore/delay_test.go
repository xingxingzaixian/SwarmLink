package shotcore_test

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/swarmlink/swarmlink/internal/infra/clock"
	"github.com/swarmlink/swarmlink/internal/shotcore"
)

func TestDelayGateFiresAfterDuration(t *testing.T) {
	clk := clock.NewFake(time.Unix(0, 0))
	g := shotcore.NewDelayGate(clk)
	var fired atomic.Bool
	g.Start(5*time.Second, func() { fired.Store(true) })
	if fired.Load() {
		t.Fatal("must not fire immediately")
	}
	clk.Advance(4 * time.Second)
	time.Sleep(20 * time.Millisecond)
	if fired.Load() {
		t.Fatal("fired too early")
	}
	clk.Advance(1 * time.Second)
	deadline := time.Now().Add(time.Second)
	for !fired.Load() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !fired.Load() {
		t.Fatal("expected fire")
	}
}

func TestDelayGateCancel(t *testing.T) {
	clk := clock.NewFake(time.Unix(0, 0))
	g := shotcore.NewDelayGate(clk)
	var fired atomic.Bool
	g.Start(5*time.Second, func() { fired.Store(true) })
	g.Cancel()
	clk.Advance(10 * time.Second)
	time.Sleep(30 * time.Millisecond)
	if fired.Load() {
		t.Fatal("cancelled gate must not fire")
	}
}

func TestDelayGateRestartCancelsPrevious(t *testing.T) {
	clk := clock.NewFake(time.Unix(0, 0))
	g := shotcore.NewDelayGate(clk)
	var n atomic.Int32
	g.Start(5*time.Second, func() { n.Add(1) })
	g.Start(5*time.Second, func() { n.Add(1) })
	clk.Advance(5 * time.Second)
	deadline := time.Now().Add(time.Second)
	for n.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	if got := n.Load(); got != 1 {
		t.Fatalf("fires=%d want 1 (second start replaces first)", got)
	}
}
