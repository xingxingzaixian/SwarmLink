package app

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/swarmlink/swarmlink/internal/adapters/store/mem"
	"github.com/swarmlink/swarmlink/internal/domain/identity"
	"github.com/swarmlink/swarmlink/internal/domain/peer"
	"github.com/swarmlink/swarmlink/internal/domain/ports"
	"github.com/swarmlink/swarmlink/internal/domain/protocol"
	"github.com/swarmlink/swarmlink/internal/domain/transfer"
	"github.com/swarmlink/swarmlink/internal/infra/clock"
	"github.com/swarmlink/swarmlink/internal/infra/eventbus"
)

// C-06 / C-09 的应用层用例。
//
// 重点不在「能不能连上」，而在两件容易做错的事：
//   - 中继帧必须与直连帧【完全同构】（否则位图/重试/校验会各写一套）；
//   - 服务端目录是转述，不能让它污染「同网段邻居」这类计数。

// fakeRelayPort 是中继通道的替身。
type fakeRelayPort struct {
	mu     sync.Mutex
	open   bool
	opens  []ports.RelayOpenRequest
	datas  [][]byte
	closes []string
	result ports.RelayOpenResult
}

func (f *fakeRelayPort) Connected() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.open
}

func (f *fakeRelayPort) OpenRelay(_ context.Context, req ports.RelayOpenRequest) (ports.RelayOpenResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.opens = append(f.opens, req)
	if f.result == (ports.RelayOpenResult{}) {
		return ports.RelayOpenResult{OK: true}, nil
	}
	return f.result, nil
}

func (f *fakeRelayPort) SendRelayData(_ context.Context, transferID string, data []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.datas = append(f.datas, append([]byte(nil), data...))
	return nil
}

func (f *fakeRelayPort) CloseRelay(_ context.Context, transferID, reason string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closes = append(f.closes, transferID+":"+reason)
	return nil
}

func (f *fakeRelayPort) openCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.opens)
}

func (f *fakeRelayPort) lastData() ([]byte, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.datas) == 0 {
		return nil, false
	}
	return f.datas[len(f.datas)-1], true
}

// recordingSink 记录中继解出来的帧。
type recordingFrameSink struct {
	mu     sync.Mutex
	frames []protocol.Frame
	sess   ports.Session
}

func (s *recordingFrameSink) Handle(sess ports.Session, f protocol.Frame) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.frames = append(s.frames, f)
	s.sess = sess
}

func (s *recordingFrameSink) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.frames)
}

// relayPolicy 返回一个固定策略的来源。
func relayPolicy(p ports.ServerPolicy) ports.ServerPolicySource {
	return func() (ports.ServerPolicy, bool) { return p, true }
}

// 发送侧：申请中继 → 用同一条会话发帧 → 关闭。
func TestRelayAppOpenSessionCarriesProtocolFrames(t *testing.T) {
	self := mustNodeID(t, testSelfHex)
	peerID := mustNodeID(t, testPeerHex)
	port := &fakeRelayPort{open: true}
	ra := NewRelayApp(self, port, nil, relayPolicy(ports.ServerPolicy{RelayEnabled: true}), nil, nil)

	sess, err := ra.OpenRelaySession(context.Background(), peerID, "job-1", "a.bin", 10)
	if err != nil {
		t.Fatalf("OpenRelaySession: %v", err)
	}
	if port.openCount() != 1 {
		t.Fatalf("应申请一次中继，实际 %d 次", port.openCount())
	}

	// 帧必须与直连完全同构：同一个 protocol.Frame，编码后由服务端原样转发。
	if err := sess.Send(protocol.New(protocol.TypeFileMeta, []byte("meta"))); err != nil {
		t.Fatalf("Send: %v", err)
	}
	raw, ok := port.lastData()
	if !ok {
		t.Fatal("没有发出中继数据")
	}
	frame, err := protocol.DecodeFrame(raw)
	if err != nil {
		t.Fatalf("中继数据不是合法的内层帧: %v", err)
	}
	if frame.Type != protocol.TypeFileMeta || string(frame.Payload) != "meta" {
		t.Fatalf("内层帧不对：type=%d payload=%q", frame.Type, frame.Payload)
	}

	if err := sess.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	port.mu.Lock()
	closed := len(port.closes)
	port.mu.Unlock()
	if closed != 1 {
		t.Fatalf("关闭中继应通知服务端一次，实际 %d 次", closed)
	}
}

// 三道闸门：策略未开放、文件超限、服务端未连接时都不能申请中继。
func TestRelayAppRefusesWithoutPolicyOrWithinLimits(t *testing.T) {
	self := mustNodeID(t, testSelfHex)
	peerID := mustNodeID(t, testPeerHex)

	// 策略未开放中继。
	port := &fakeRelayPort{open: true}
	ra := NewRelayApp(self, port, nil, relayPolicy(ports.ServerPolicy{RelayEnabled: false}), nil, nil)
	if _, err := ra.OpenRelaySession(context.Background(), peerID, "j", "a.bin", 1); err == nil {
		t.Fatal("策略未开放中继时不应成功")
	}
	if ra.Enabled() {
		t.Fatal("Enabled 应为 false")
	}

	// 文件超过中继上限。
	ra2 := NewRelayApp(self, port, nil,
		relayPolicy(ports.ServerPolicy{RelayEnabled: true, RelayMaxFileSize: 100}), nil, nil)
	if _, err := ra2.OpenRelaySession(context.Background(), peerID, "j", "big.bin", 101); err == nil {
		t.Fatal("超过中继上限的文件不应成功")
	}
	if port.openCount() != 0 {
		t.Fatalf("被闸门拦下时不该发申请，实际 %d 次", port.openCount())
	}

	// 服务端未连接。
	port3 := &fakeRelayPort{open: false}
	ra3 := NewRelayApp(self, port3, nil, relayPolicy(ports.ServerPolicy{RelayEnabled: true}), nil, nil)
	if _, err := ra3.OpenRelaySession(context.Background(), peerID, "j", "a.bin", 1); err == nil {
		t.Fatal("服务端未连接时不应成功")
	}
}

// 接收侧：服务端的 OPEN 建立会话，DATA 被解成帧交给 Router，CLOSE 收尾。
func TestRelayAppAcceptsInboundSession(t *testing.T) {
	self := mustNodeID(t, testSelfHex)
	from := mustNodeID(t, testPeerHex)
	port := &fakeRelayPort{open: true}
	sink := &recordingFrameSink{}
	ra := NewRelayApp(self, port, sink, relayPolicy(ports.ServerPolicy{RelayEnabled: true}), nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ra.Start(ctx)

	ra.HandleRelay(ports.RelayEvent{
		Kind: ports.RelayEventOpen, TransferID: "job-7",
		From: from.String(), FileName: "b.bin", FileSize: 5,
	})
	awaitChat(t, "建立入站中继会话", func() bool { return ra.sessionOf("job-7") != nil })

	ra.HandleRelay(ports.RelayEvent{
		Kind: ports.RelayEventData, TransferID: "job-7",
		Data: protocol.EncodeFrame(protocol.New(protocol.TypeFileChunk, []byte("chunk"))),
	})
	awaitChat(t, "中继数据交给 Router", func() bool { return sink.count() == 1 })

	ra.HandleRelay(ports.RelayEvent{
		Kind: ports.RelayEventClose, TransferID: "job-7", Reason: "对方取消",
	})
	awaitChat(t, "中继关闭后会话被回收", func() bool { return ra.sessionOf("job-7") == nil })
}

// fakeRelayProvider 是中继会话提供者的替身。
type fakeRelayProvider struct {
	mu    sync.Mutex
	calls int
	sess  ports.Session
}

func (p *fakeRelayProvider) Enabled() bool { return true }

func (p *fakeRelayProvider) OpenRelaySession(
	_ context.Context,
	_ identity.NodeID,
	_, _ string,
	_ int64,
) (ports.Session, error) {
	p.mu.Lock()
	p.calls++
	p.mu.Unlock()
	return p.sess, nil
}

func (p *fakeRelayProvider) callCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

// P2P 不可达时应改走兜底中继，并把任务标记成「经服务器」。
func TestSendFallsBackToRelayWhenDirectUnreachable(t *testing.T) {
	peerID := mustNodeID(t, testPeerHex)
	fc := clock.NewFake(time.Unix(1_700_000_000, 0))
	peers := mem.NewPeers(fc)
	if err := peers.Upsert(peer.Peer{
		NodeID: peerID, State: peer.StateOnline, LastAddr: "127.0.0.1:9", LastSeen: fc.Now(),
	}); err != nil {
		t.Fatal(err)
	}

	provider := &fakeRelayProvider{sess: &capturingSession{peer: peerID}}
	a := NewTransferApp(identity.NodeID{}, &stubTransferRepo{}, nil, noConns{}, peers,
		eventbus.New(), fc, nil)
	a.Relay = provider
	a.ChunkSize = 1024

	dir := t.TempDir()
	path := filepath.Join(dir, "a.bin")
	if err := os.WriteFile(path, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 假时钟不会自己走：推进一次让「等对端回位图」的 10 秒超时到期。
	// 这里故意不回位图 ACK —— 真实中继里对端不回 ACK 时也该超时退出，
	// 而不是永远挂着（那会把调用方一起挂住）。
	go func() {
		time.Sleep(30 * time.Millisecond)
		fc.Advance(11 * time.Second)
	}()

	job, err := a.SendFile(context.Background(), peerID, path)
	// 「对方够不着」不是错误：任务转入等待（对方上线后仍可走直连），
	// 所以这里期望的是 err == nil + 状态为等待。
	if err != nil {
		t.Fatalf("对端够不着应转入等待而不是报错: %v", err)
	}
	if provider.callCount() != 1 {
		t.Fatalf("直连不可达时应申请一次中继，实际 %d 次", provider.callCount())
	}
	if !job.ViaRelay {
		t.Fatal("走了中继的任务必须标记 ViaRelay（界面要区分是否经服务器）")
	}
	if job.Status != transfer.StateIdle || job.WaitReason != "peer_offline" {
		t.Fatalf("任务应处于等待态：status=%s reason=%s", job.Status, job.WaitReason)
	}
}

func TestMergeServerPeersMarksGossipSource(t *testing.T) {
	self := mustNodeID(t, testSelfHex)
	other := mustNodeID(t, testPeerHex)
	clk := clock.NewFake(time.Unix(1_700_000_000, 0))
	dir := mem.NewPeers(clk)
	d := NewDiscoveryApp(self, nil, dir, nil, nil, nil, eventbus.New(), clk, nil)

	written := d.MergeServerPeers([]ports.ServerPeer{
		{ClientID: other.String(), Nickname: "乙", Addr: "10.0.0.2:1234", Version: "1.2.3"},
	})
	if written != 1 {
		t.Fatalf("应合并一条，写入 %d 条", written)
	}
	got, ok := dir.Get(other)
	if !ok {
		t.Fatal("目录里没有该节点")
	}
	if got.DisplayName != "乙" || got.State != peer.StateDiscovered {
		t.Fatalf("合并结果不对：%+v", got)
	}
	if got.Source != peer.SourceGossip {
		t.Fatalf("服务端目录的来源应是 gossip（不计入同网段邻居），得到 %q", got.Source)
	}
	if got.AppVersion != "1.2.3" {
		t.Fatalf("版本应落在转述字段里：%+v", got)
	}
}
