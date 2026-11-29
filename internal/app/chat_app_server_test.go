package app

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/swarmlink/swarmlink/internal/adapters/store/mem"
	"github.com/swarmlink/swarmlink/internal/domain/message"
	"github.com/swarmlink/swarmlink/internal/domain/ports"
	"github.com/swarmlink/swarmlink/internal/infra/clock"
	"github.com/swarmlink/swarmlink/internal/infra/eventbus"
)

// C-01 的应用层用例：服务端托管只是兜底，P2P 成功时绝不能碰服务端；
// P2P 失败时同一条消息改走服务端，并在服务端确认托管后出队。

type fakeMessenger struct {
	mu        sync.Mutex
	connected bool
	result    ports.ServerSendResult
	err       error
	sent      []ports.ServerMessage
}

func (f *fakeMessenger) Connected() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.connected
}

func (f *fakeMessenger) SendOffline(_ context.Context, m ports.ServerMessage) (ports.ServerSendResult, error) {
	f.mu.Lock()
	f.sent = append(f.sent, m)
	res, err := f.result, f.err
	f.mu.Unlock()
	if err != nil {
		return ports.ServerSendResult{}, err
	}
	if res.MsgID == "" {
		res.MsgID = m.MsgID
	}
	return res, nil
}

func (f *fakeMessenger) calls() []ports.ServerMessage {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]ports.ServerMessage(nil), f.sent...)
}

func awaitChat(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("等待超时：%s", what)
}

// newServerChatApp 造一个「P2P 永远连不上」的 ChatApp，用来观察服务端兜底路径。
func newServerChatApp(t *testing.T) (*ChatApp, *mem.Messages, *fakeMessenger) {
	t.Helper()
	clk := clock.New()
	store := mem.NewMessages(clk)
	bus := eventbus.New()
	self := mustNodeID(t, testSelfHex)
	capp := NewChatApp(self, store, noConns{}, mem.NewPeers(clk), bus, clk, nil)
	fm := &fakeMessenger{
		connected: true,
		result:    ports.ServerSendResult{OK: true, Stored: true},
	}
	capp.SetServer(fm)
	return capp, store, fm
}

// P2P 不可用时改走服务端；服务端已托管即可出队（对方上线后按游标补齐）。
func TestSendFallsBackToServerWhenP2PUnavailable(t *testing.T) {
	capp, store, fm := newServerChatApp(t)
	peerID := mustNodeID(t, testPeerHex)

	msg, err := capp.SendMessage(context.Background(), peerID, "离线也能收到")
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}

	awaitChat(t, "消息被标记为已送达", func() bool {
		m, ok := store.Get(msg.MsgID)
		return ok && m.State == message.StateDelivered
	})
	sent := fm.calls()
	if len(sent) != 1 {
		t.Fatalf("服务端托管次数 = %d，期望 1", len(sent))
	}
	if sent[0].MsgID != msg.MsgID {
		t.Errorf("托管 msg_id = %q，期望 %q", sent[0].MsgID, msg.MsgID)
	}
	// 这条消息的 conv_id 必须是对称 ID：服务端只透传，接收端会自己再算一遍。
	if sent[0].ConvID != message.DirectConvID(capp.self, peerID) {
		t.Errorf("托管 conv_id = %q，期望对称 ID", sent[0].ConvID)
	}
	if due, err := store.Due(time.Now().Add(time.Hour), 100); err != nil || len(due) != 0 {
		t.Fatalf("已托管的消息不该留在 outbox：due=%v err=%v", due, err)
	}
}

// 服务端拒绝时不能把消息当成功：必须留在 outbox 等下一次重试。
func TestSendKeepsPendingWhenServerRejects(t *testing.T) {
	capp, store, fm := newServerChatApp(t)
	fm.result = ports.ServerSendResult{OK: false, Reason: "未授权"}
	peerID := mustNodeID(t, testPeerHex)

	msg, err := capp.SendMessage(context.Background(), peerID, "会被拒绝")
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}

	awaitChat(t, "尝试过服务端托管", func() bool { return len(fm.calls()) == 1 })
	if m, ok := store.Get(msg.MsgID); !ok || m.State != message.StatePending {
		t.Fatalf("被拒绝后状态应为 pending，got %+v ok=%v", m.State, ok)
	}
	due, err := store.Due(time.Now().Add(time.Hour), 100)
	if err != nil || len(due) != 1 {
		t.Fatalf("被拒绝的消息必须留在 outbox：due=%v err=%v", due, err)
	}
}

// 服务端未连接时不该把消息当成「已托管」。
func TestSendSkipsServerWhenNotConnected(t *testing.T) {
	capp, store, fm := newServerChatApp(t)
	fm.connected = false
	peerID := mustNodeID(t, testPeerHex)

	msg, err := capp.SendMessage(context.Background(), peerID, "服务端离线")
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	if len(fm.calls()) != 0 {
		t.Fatal("未连接时不该调用服务端")
	}
	if m, _ := store.Get(msg.MsgID); m.State != message.StatePending {
		t.Fatalf("状态应为 pending，got %q", m.State)
	}
}

// P2P 成功时服务端必须一次都不碰（增强只是兜底，不能变成主路径）。
func TestSendDoesNotTouchServerWhenP2PSucceeds(t *testing.T) {
	clk := clock.New()
	store := mem.NewMessages(clk)
	self := mustNodeID(t, testSelfHex)
	peerID := mustNodeID(t, testPeerHex)
	conns := newAckEagerConns(peerID)
	capp := NewChatApp(self, store, conns, mem.NewPeers(clk), eventbus.New(), clk, nil)
	conns.sess.chat = capp
	fm := &fakeMessenger{connected: true, result: ports.ServerSendResult{OK: true, Stored: true}}
	capp.SetServer(fm)

	msg, err := capp.SendMessage(context.Background(), peerID, "在线直连")
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	awaitChat(t, "P2P ACK 生效", func() bool {
		m, ok := store.Get(msg.MsgID)
		return ok && m.State == message.StateDelivered
	})
	if len(fm.calls()) != 0 {
		t.Fatalf("P2P 成功时不该调用服务端，got %+v", fm.calls())
	}
}

// 服务端下发的消息：按对称 conv_id 落库、幂等、只通知 UI 一次。
func TestHandleServerMessageIdempotent(t *testing.T) {
	clk := clock.New()
	store := mem.NewMessages(clk)
	bus := eventbus.New()
	self := mustNodeID(t, testSelfHex)
	peerID := mustNodeID(t, testPeerHex)

	var mu sync.Mutex
	received := 0
	bus.Subscribe(eventbus.TopicChatReceived, func(payload any) {
		mu.Lock()
		received++
		mu.Unlock()
	})
	capp := NewChatApp(self, store, noConns{}, mem.NewPeers(clk), bus, clk, nil)

	sm := ports.ServerMessage{
		Seq: 1, MsgID: "m-srv-1", ConvID: "对端视角的乱码",
		SenderID: peerID.String(), RecipientID: self.String(),
		Content: "来自服务端", MsgType: "text", SentAt: clk.Now().UnixMilli(),
	}
	for i := 0; i < 2; i++ {
		if err := capp.HandleServerMessage(sm); err != nil {
			t.Fatalf("第 %d 次落库: %v", i+1, err)
		}
	}

	m, ok := store.Get("m-srv-1")
	if !ok {
		t.Fatal("服务端消息未落库")
	}
	if m.ConvID != message.DirectConvID(self, peerID) {
		t.Errorf("conv_id = %q，期望对称 ID", m.ConvID)
	}
	if m.Direction != message.DirectionIn || m.State != message.StateDelivered {
		t.Errorf("入站消息应为 in/delivered，got %s/%s", m.Direction, m.State)
	}
	mu.Lock()
	defer mu.Unlock()
	if received != 1 {
		t.Fatalf("重复下发只应通知 UI 一次，got %d", received)
	}
}

// 群消息在 M4 之前必须跳过但不报错：报错会让游标停在这一条上反复拉取。
func TestHandleServerMessageSkipsGroup(t *testing.T) {
	capp, store, _ := newServerChatApp(t)
	err := capp.HandleServerMessage(ports.ServerMessage{
		Seq: 2, MsgID: "g-1", SenderID: mustNodeID(t, testPeerHex).String(), GroupID: "grp",
	})
	if err != nil {
		t.Fatalf("群消息不应报错: %v", err)
	}
	if _, ok := store.Get("g-1"); ok {
		t.Fatal("M1 阶段不该把群消息当单聊落库")
	}
}
