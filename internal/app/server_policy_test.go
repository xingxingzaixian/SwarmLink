package app

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/swarmlink/swarmlink/internal/domain/ports"
	"github.com/swarmlink/swarmlink/internal/domain/share"
	"github.com/swarmlink/swarmlink/internal/infra/clock"
	"github.com/swarmlink/swarmlink/internal/infra/eventbus"
)

// C-07 / C-08 的应用层用例。
//
// 这一层的错误最贵：策略只存不执行时，界面一切正常，直到用户自己发现
// 「文件发不出去」「共享对方看不到」。所以每个用例都断言「行为变了」，
// 而不是「字段被保存了」。

// recordingSink 记录 PresenceApp 上报的状态。
type recordingSink struct {
	mu      sync.Mutex
	states  []string
	details []string
	eps     []ports.ServerEndpoint
}

func (s *recordingSink) OnServerState(state, detail string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.states = append(s.states, state)
	s.details = append(s.details, detail)
}

func (s *recordingSink) OnServerEndpoint(ep ports.ServerEndpoint) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.eps = append(s.eps, ep)
}

func (s *recordingSink) OnServerInfo(ports.ServerPolicy, ports.ServerLicense) {}

func (s *recordingSink) hasState(state string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, got := range s.states {
		if got == state {
			return true
		}
	}
	return false
}

func (s *recordingSink) endpointCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.eps)
}

// 策略是「后到的覆盖」，且只在真的变化时通知 UI。
//
// SYNC_RESP 每 30s 重发同一份策略，无条件发事件会把设置页变成定时刷新。
func TestServerAppPolicyChangesOnlyOnDiff(t *testing.T) {
	bus := eventbus.New()
	sa := NewServerApp(clock.NewFake(time.Unix(1_700_000_000, 0)), bus, nil)

	if _, ok := sa.Policy(); ok {
		t.Fatal("还没下发时 Policy() 必须返回 false")
	}
	if st := sa.Status(); st.State != ports.ServerStateDisabled {
		t.Fatalf("初始状态应为 disabled，得到 %q", st.State)
	}

	var mu sync.Mutex
	events := 0
	bus.Subscribe(eventbus.TopicServerStatus, func(any) {
		mu.Lock()
		events++
		mu.Unlock()
	})

	first := ports.ServerPolicy{MaxFileSize: 100, InfoItemLimit: 10}
	sa.OnServerInfo(first, ports.ServerLicense{Valid: true, Edition: "enterprise"})
	if _, ok := sa.Policy(); !ok {
		t.Fatal("下发后 Policy() 应为 true")
	}
	if got := sa.Status().Policy.MaxFileSize; got != 100 {
		t.Fatalf("策略未落库：%d", got)
	}

	// 同值重复下发：不发事件。
	sa.OnServerInfo(first, ports.ServerLicense{Valid: true, Edition: "enterprise"})
	mu.Lock()
	got := events
	mu.Unlock()
	if got != 1 {
		t.Fatalf("同值重复下发不该发事件，events=%d", got)
	}

	// 变了才发。
	sa.OnServerInfo(ports.ServerPolicy{MaxFileSize: 200}, ports.ServerLicense{Valid: true})
	mu.Lock()
	got = events
	mu.Unlock()
	if got != 2 {
		t.Fatalf("策略变化应发事件，events=%d", got)
	}
}

// 策略变化回调只在变化时触发（PresenceApp 靠它调整心跳，重复触发会反复断连）。
func TestServerAppPolicyHookOnlyOnChange(t *testing.T) {
	sa := NewServerApp(clock.NewFake(time.Unix(1_700_000_000, 0)), eventbus.New(), nil)

	var mu sync.Mutex
	calls := 0
	var last ports.ServerPolicy
	sa.SetPolicyHook(func(p ports.ServerPolicy) {
		mu.Lock()
		calls++
		last = p
		mu.Unlock()
	})

	sa.OnServerInfo(ports.ServerPolicy{PresenceIntervalSec: 20}, ports.ServerLicense{})
	sa.OnServerInfo(ports.ServerPolicy{PresenceIntervalSec: 20}, ports.ServerLicense{})
	sa.OnServerInfo(ports.ServerPolicy{PresenceIntervalSec: 60}, ports.ServerLicense{})

	mu.Lock()
	defer mu.Unlock()
	if calls != 2 {
		t.Fatalf("回调次数 = %d，期望 2（首次 + 变化）", calls)
	}
	if last.PresenceIntervalSec != 60 {
		t.Fatalf("回调拿到的是旧策略：%+v", last)
	}
}

// 鉴权被拒走长退避，并且状态要变成 rejected（设置页据此提示「去改配置」）。
func TestPresenceRejectedUsesLongBackoff(t *testing.T) {
	rep := &fakeReporter{
		started: make(chan struct{}, 4),
		runErr:  fmt.Errorf("%w: 授权已到期", ports.ErrServerAuthRejected),
	}
	p := newTestPresence(rep)
	p.authBackoff = 250 * time.Millisecond
	sink := &recordingSink{}
	p.Sink = sink

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// 先 Start 再 Apply：Apply 会塞一个「立即重连」信号，先 Start 才能确保
	// 那个信号在下一次连接前就被消费掉，测到的退避才是拒绝分支的退避。
	p.Start(ctx)
	p.Apply(PresenceConfig{Enabled: true, Addr: "127.0.0.1:9443", Interval: 20 * time.Millisecond})

	waitPresenceFor(t, "进入被拒状态", 2*time.Second, func() bool {
		return sink.hasState(ports.ServerStateRejected)
	})
	if _, runs := rep.counts(); runs != 1 {
		t.Fatalf("第一次连接后应进入等待，runs=%d", runs)
	}
	// 普通退避是 20ms，这里必须还在长退避里。
	time.Sleep(120 * time.Millisecond)
	if _, runs := rep.counts(); runs != 1 {
		t.Fatalf("长退避期间不该重连，runs=%d", runs)
	}
}

// 服务端策略的心跳间隔优先于本地配置；0 表示没下发，不覆盖本地值。
func TestPresencePolicyIntervalOverridesLocal(t *testing.T) {
	rep := &fakeReporter{started: make(chan struct{}, 2)}
	p := newTestPresence(rep)
	p.SetPolicy(ports.ServerPolicy{PresenceIntervalSec: 45})

	p.Apply(PresenceConfig{Enabled: true, Addr: "127.0.0.1:9443", Interval: 20 * time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p.Start(ctx)

	waitPresenceFor(t, "建立连接", 2*time.Second, func() bool {
		_, runs := rep.counts()
		return runs == 1
	})
	if got := rep.lastInterval(); got != 45*time.Second {
		t.Fatalf("心跳间隔 = %v，期望策略值 45s", got)
	}

	// 未下发（0）时不覆盖本地配置。
	p2 := newTestPresence(&fakeReporter{started: make(chan struct{}, 1)})
	p2.SetPolicy(ports.ServerPolicy{})
	if got := p2.effectiveInterval(3 * time.Second); got != 3*time.Second {
		t.Fatalf("未下发策略时应沿用本地值，得到 %v", got)
	}
}

// 发送侧执行 max_file_size：超限在算哈希与拨号之前就拒绝。
func TestSendRejectsFileOverServerLimit(t *testing.T) {
	f := newShareFixture(t)
	writeFile(t, filepath.Join(f.rootDir, "big.bin"), "0123456789") // 10 字节

	f.trans.ServerPolicy = func() (ports.ServerPolicy, bool) {
		return ports.ServerPolicy{MaxFileSize: 4}, true
	}
	_, err := f.trans.SendFile(context.Background(), f.peerID, filepath.Join(f.rootDir, "big.bin"))
	if err == nil {
		t.Fatal("超过服务端上限的文件必须被拒绝")
	}
	if !strings.Contains(err.Error(), "服务端允许的单文件上限") {
		t.Fatalf("错误信息应说明是服务端上限：%v", err)
	}

	// 没有策略时不受影响（服务端只是增强）。
	f.trans.ServerPolicy = nil
	if _, err := f.trans.SendFile(context.Background(), f.peerID, filepath.Join(f.rootDir, "big.bin")); err != nil {
		t.Fatalf("无策略时不该被本地拦截：%v", err)
	}
}

// 发布共享时执行 info_item_limit：超限的清单传不到服务端，
// 本地若显示「发布成功」，对方只会看到空共享。
func TestPublishRejectsOverInfoItemLimit(t *testing.T) {
	f := newShareFixture(t)
	writeFile(t, filepath.Join(f.rootDir, "a.txt"), "1")
	writeFile(t, filepath.Join(f.rootDir, "b.txt"), "2")

	f.app.ServerPolicy = func() (ports.ServerPolicy, bool) {
		return ports.ServerPolicy{InfoItemLimit: 1}, true
	}
	_, err := f.app.Publish(context.Background(), PublishRequest{
		RootPath:   f.rootDir,
		Name:       "超限共享",
		Visibility: share.Visibility{Type: share.VisibilityAll},
	})
	if err == nil {
		t.Fatal("条目超限的共享必须被拒绝")
	}
	if !strings.Contains(err.Error(), "超过服务端允许的 1") {
		t.Fatalf("错误信息应给出上限：%v", err)
	}
}

// 托管配额预检：配额不足时连 INIT 都不发（更不该先算一遍哈希）。
func TestHostFileRejectsOverQuotaLocally(t *testing.T) {
	_, host, ha, sh := newHostingFixture(t)
	// 共享里已托管 7 字节，策略上限 10 → 剩余 3，而 a.txt 是 5 字节。
	host.usage = ports.BlobUsage{Used: 7, Quota: 10}
	ha.ServerPolicy = func() (ports.ServerPolicy, bool) {
		return ports.ServerPolicy{ContentQuotaBytes: 10}, true
	}

	_, err := ha.HostFile(context.Background(), sh.ID, "a.txt")
	if err == nil {
		t.Fatal("配额不足时必须拒绝托管")
	}
	if !strings.Contains(err.Error(), "剩余托管配额") {
		t.Fatalf("错误信息应给出剩余配额：%v", err)
	}
	if host.initCalls != 0 {
		t.Fatalf("预检失败不该发 BLOB_INIT，发了 %d 次", host.initCalls)
	}
}
