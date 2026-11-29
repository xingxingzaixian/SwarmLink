package app

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/swarmlink/swarmlink/internal/domain/identity"
	"github.com/swarmlink/swarmlink/internal/domain/ports"
	"github.com/swarmlink/swarmlink/internal/infra/clock"
)

type fakeReporter struct {
	mu         sync.Mutex
	probeCalls int
	probeErrs  int
	runCalls   int
	lastInfo   ports.PresenceInfo
	// runErr 非空时 Run 立即返回它（模拟鉴权/策略拒绝），
	// 空值保持原语义：阻塞到 ctx 取消。
	runErr    error
	intervals []time.Duration
	started   chan struct{}
}

func (f *fakeReporter) Probe(ctx context.Context, addr string) (ports.ServerEndpoint, error) {
	f.mu.Lock()
	f.probeCalls++
	fail := f.probeErrs > 0
	if fail {
		f.probeErrs--
	}
	f.mu.Unlock()
	if fail {
		return ports.ServerEndpoint{}, errors.New("no server")
	}
	return ports.ServerEndpoint{Addr: "127.0.0.1:9443", Name: "fake"}, nil
}

func (f *fakeReporter) Run(ctx context.Context, ep ports.ServerEndpoint, info ports.PresenceInfo, token string, interval time.Duration) error {
	f.mu.Lock()
	f.runCalls++
	f.lastInfo = info
	f.intervals = append(f.intervals, interval)
	fail := f.runErr
	f.mu.Unlock()
	select {
	case f.started <- struct{}{}:
	default:
	}
	if fail != nil {
		return fail
	}
	<-ctx.Done()
	return nil
}

// lastInterval 返回最近一次连接使用的心跳间隔。
func (f *fakeReporter) lastInterval() time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.intervals) == 0 {
		return 0
	}
	return f.intervals[len(f.intervals)-1]
}

func (f *fakeReporter) counts() (probes, runs int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.probeCalls, f.runCalls
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func waitPresenceFor(t *testing.T, what string, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("等待超时：%s", what)
}

func newTestPresence(rep *fakeReporter) *PresenceApp {
	p := NewPresenceApp(identity.NodeID{}, rep, clock.New(), discardLogger())
	p.Info = func() ports.PresenceInfo {
		return ports.PresenceInfo{ClientID: "client-1", Nickname: "小蜂"}
	}
	p.backoffBase = 20 * time.Millisecond
	p.maxBackoff = 40 * time.Millisecond
	return p
}

func TestPresenceConnectsAndAppliesConfigImmediately(t *testing.T) {
	rep := &fakeReporter{started: make(chan struct{}, 1)}
	p := newTestPresence(rep)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	p.Apply(PresenceConfig{Enabled: true, Addr: "127.0.0.1:9443", Interval: 50 * time.Millisecond})
	p.Start(ctx)
	waitPresenceFor(t, "首次上报", time.Second, func() bool { _, runs := rep.counts(); return runs == 1 })

	rep.mu.Lock()
	info := rep.lastInfo
	rep.mu.Unlock()
	if info.ClientID != "client-1" || info.Nickname != "小蜂" {
		t.Fatalf("上报信息 = %+v", info)
	}

	// 关闭开关必须立刻断开，而不是等下一次心跳超时。
	p.Apply(PresenceConfig{Enabled: false, Addr: "127.0.0.1:9443", Interval: 50 * time.Millisecond})
	time.Sleep(150 * time.Millisecond)
	_, runs := rep.counts()
	if runs != 1 {
		t.Fatalf("关闭后不应再上报，runs=%d", runs)
	}

	// 重新打开后应再次连接。
	p.Apply(PresenceConfig{Enabled: true, Addr: "127.0.0.1:9443", Interval: 50 * time.Millisecond})
	waitPresenceFor(t, "重新上报", time.Second, func() bool { _, r := rep.counts(); return r == 2 })
}

func TestPresenceRetriesProbe(t *testing.T) {
	rep := &fakeReporter{started: make(chan struct{}, 1), probeErrs: 2}
	p := newTestPresence(rep)
	p.Apply(PresenceConfig{
		Enabled: true, AutoDiscover: true,
		DiscoverAddrs: []string{"127.0.0.1:9555"},
		Interval:      50 * time.Millisecond,
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p.Start(ctx)

	waitPresenceFor(t, "探测失败后重试并连上", 2*time.Second, func() bool { _, runs := rep.counts(); return runs == 1 })
	probes, _ := rep.counts()
	if probes < 3 {
		t.Fatalf("probes = %d, want >= 3", probes)
	}
}

func TestPresenceDisabledDoesNothing(t *testing.T) {
	rep := &fakeReporter{started: make(chan struct{}, 1)}
	p := newTestPresence(rep)
	p.Apply(PresenceConfig{Enabled: false})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p.Start(ctx)

	time.Sleep(80 * time.Millisecond)
	probes, runs := rep.counts()
	if probes != 0 || runs != 0 {
		t.Fatalf("关闭状态下不应有任何网络动作：probes=%d runs=%d", probes, runs)
	}
}
