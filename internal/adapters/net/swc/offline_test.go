package swc

import (
	"context"
	"errors"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/swarmlink/swarmlink/internal/domain/ports"
)

// 这些用例用假 TCP 服务端跑完整握手，验证 C-01 的三条路径：
//   - MSG_SEND / MSG_SEND_ACK 往返（发送侧托管）
//   - SYNC_REQ / SYNC_RESP / MSG_ACK 增量补齐（接收侧、游标）
//   - MSG_DELIVER 实时推送（在线接收）
//
// 不去连真实 swarm-core：协议细节（字段名、帧类型）由本包的编解码覆盖，
// 而「服务端真的这么实现」属于跨仓的端到端验证，不该由单元测试承担。

// fakeServer 是一个只实现握手 + 离线消息的最小服务端。
type fakeServer struct {
	ln net.Listener

	// syncResp 决定每个 SYNC_REQ 的应答；nil 时回空批次。
	syncResp func(cursor int64) syncResp
	// onReady 在握手（PRESENCE_ACK）完成后调用一次，用于推送 MSG_DELIVER。
	onReady func(conn net.Conn)
	// onOther 处理未专门实现的分发（共享索引等扩展报文）。
	onOther func(conn net.Conn, typ byte, payload []byte)
	// sendAck 是 MSG_SEND 的应答内容；零值时回 OK+Stored。
	sendAck *msgSendAck

	mu      sync.Mutex
	cursors []int64
	acks    []int64
}

func newFakeServer(t *testing.T) *fakeServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	fs := &fakeServer{ln: ln}
	t.Cleanup(func() { _ = ln.Close() })
	go fs.accept()
	return fs
}

func (s *fakeServer) addr() string { return s.ln.Addr().String() }

func (s *fakeServer) accept() {
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}
		go s.handle(conn)
	}
}

func (s *fakeServer) handle(conn net.Conn) {
	defer conn.Close()
	ready := false
	for {
		f, err := ReadFrame(conn)
		if err != nil {
			return
		}
		switch f.Type {
		case TypeHello:
			payload, _ := encode(helloAck{ServerID: "sid", ServerName: "fake", ProtoVersion: 1})
			_ = WriteFrame(conn, TypeHelloAck, payload)
		case TypeAuth:
			payload, _ := encode(authAck{OK: true})
			_ = WriteFrame(conn, TypeAuthAck, payload)
		case TypePresenceReg:
			payload, _ := encode(presenceAck{OK: true})
			_ = WriteFrame(conn, TypePresenceAck, payload)
			if !ready {
				ready = true
				if s.onReady != nil {
					s.onReady(conn)
				}
			}
		case TypeSyncReq:
			var req syncReq
			_ = decode(f.Payload, &req)
			s.mu.Lock()
			s.cursors = append(s.cursors, req.Cursor)
			s.mu.Unlock()

			resp := syncResp{NextCursor: req.Cursor}
			if s.syncResp != nil {
				resp = s.syncResp(req.Cursor)
			}
			payload, _ := encode(resp)
			_ = WriteFrame(conn, TypeSyncResp, payload)
		case TypeMsgSend:
			var m msgSend
			_ = decode(f.Payload, &m)
			ack := msgSendAck{MsgID: m.MsgID, OK: true, Stored: true}
			if s.sendAck != nil {
				ack = *s.sendAck
			}
			payload, _ := encode(ack)
			_ = WriteFrame(conn, TypeMsgSendAck, payload)
		case TypeMsgAck:
			var a msgAck
			_ = decode(f.Payload, &a)
			s.mu.Lock()
			s.acks = append(s.acks, a.Cursor)
			s.mu.Unlock()
		default:
			// 共享索引（C-02）等扩展报文由各用例自己注入处理：
			// 放进同一个假服务端，省得每加一类报文就复制一遍握手。
			if s.onOther != nil {
				s.onOther(conn, f.Type, f.Payload)
			}
		}
	}
}

func (s *fakeServer) seenCursors() []int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]int64(nil), s.cursors...)
}

func (s *fakeServer) seenAcks() []int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]int64(nil), s.acks...)
}

func waitFor(t *testing.T, what string, cond func() bool) {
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

// fakeCursors 是内存版游标存储（避免测试依赖 store 实现）。
type fakeCursors struct {
	mu sync.Mutex
	v  int64
}

func (f *fakeCursors) ServerCursor() (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.v, nil
}

func (f *fakeCursors) SetServerCursor(cursor int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if cursor > f.v {
		f.v = cursor
	}
	return nil
}

func (f *fakeCursors) value() int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.v
}

func runClient(t *testing.T, c *Client, addr string) (context.CancelFunc, chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- c.Run(ctx, ports.ServerEndpoint{Addr: addr},
			ports.PresenceInfo{ClientID: "c1", Nickname: "小蜂", Version: "0.1.7"},
			"", 50*time.Millisecond)
	}()
	t.Cleanup(cancel)
	return cancel, errCh
}

func TestSendOfflineRequiresConnection(t *testing.T) {
	c := New()
	_, err := c.SendOffline(context.Background(), ports.ServerMessage{MsgID: "m1"})
	if !errors.Is(err, ErrNotConnected) {
		t.Fatalf("未连接时应返回 ErrNotConnected，got %v", err)
	}
	if c.Connected() {
		t.Fatal("未连接时 Connected 必须为 false")
	}
}

func TestSendOfflineRoundTrip(t *testing.T) {
	fs := newFakeServer(t)
	c := New()
	runClient(t, c, fs.addr())
	waitFor(t, "连接建立", c.Connected)

	res, err := c.SendOffline(context.Background(), ports.ServerMessage{
		MsgID: "m-1", ConvID: "a:b", SenderID: "a", RecipientID: "b",
		Content: "你好", MsgType: "text", SentAt: time.Now().UnixMilli(),
	})
	if err != nil {
		t.Fatalf("SendOffline: %v", err)
	}
	if !res.OK || !res.Stored || res.Delivered {
		t.Fatalf("异常应答：%+v", res)
	}
}

func TestSendOfflineDeliveredAck(t *testing.T) {
	fs := newFakeServer(t)
	fs.sendAck = &msgSendAck{MsgID: "m-2", OK: true, Stored: true, Delivered: true}
	c := New()
	runClient(t, c, fs.addr())
	waitFor(t, "连接建立", c.Connected)

	res, err := c.SendOffline(context.Background(), ports.ServerMessage{MsgID: "m-2", RecipientID: "b"})
	if err != nil {
		t.Fatalf("SendOffline: %v", err)
	}
	if !res.Delivered {
		t.Fatalf("应识别实时投递：%+v", res)
	}
}

func TestSyncAppliesMessagesAndAdvancesCursor(t *testing.T) {
	fs := newFakeServer(t)
	fs.syncResp = func(cursor int64) syncResp {
		if cursor > 0 {
			return syncResp{NextCursor: cursor}
		}
		return syncResp{
			Messages: []serverMessage{
				{Seq: 1, MsgID: "m-1", ConvID: "a:b", SenderID: "b", RecipientID: "a", Content: "一", MsgType: "text", SentAt: 1000},
				{Seq: 2, MsgID: "m-2", ConvID: "a:b", SenderID: "b", RecipientID: "a", Content: "二", MsgType: "text", SentAt: 2000},
			},
			NextCursor: 2,
		}
	}

	var mu sync.Mutex
	var got []string
	cursors := &fakeCursors{}
	c := New()
	c.Cursors = cursors
	c.Handler = func(m ports.ServerMessage) error {
		mu.Lock()
		got = append(got, m.MsgID)
		mu.Unlock()
		return nil
	}
	runClient(t, c, fs.addr())

	waitFor(t, "补齐两条消息", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(got) == 2
	})
	waitFor(t, "回 MSG_ACK", func() bool {
		for _, a := range fs.seenAcks() {
			if a == 2 {
				return true
			}
		}
		return false
	})
	if cursors.value() != 2 {
		t.Fatalf("游标应推进到 2，got %d", cursors.value())
	}
}

func TestSyncResumesFromPersistedCursor(t *testing.T) {
	fs := newFakeServer(t)
	fs.syncResp = func(cursor int64) syncResp { return syncResp{NextCursor: cursor} }

	cursors := &fakeCursors{v: 7}
	c := New()
	c.Cursors = cursors
	runClient(t, c, fs.addr())

	waitFor(t, "按持久化游标发起同步", func() bool {
		for _, cur := range fs.seenCursors() {
			if cur == 7 {
				return true
			}
		}
		return false
	})
}

func TestDeliverPersistsThenAcksSeq(t *testing.T) {
	fs := newFakeServer(t)
	fs.onReady = func(conn net.Conn) {
		payload, _ := encode(msgDeliver{Message: serverMessage{
			Seq: 9, MsgID: "m-9", ConvID: "a:b", SenderID: "b", RecipientID: "a",
			Content: "在线", MsgType: "text", SentAt: 3000,
		}})
		_ = WriteFrame(conn, TypeMsgDeliver, payload)
	}

	var mu sync.Mutex
	var got []string
	c := New()
	c.Handler = func(m ports.ServerMessage) error {
		mu.Lock()
		got = append(got, m.MsgID)
		mu.Unlock()
		return nil
	}
	runClient(t, c, fs.addr())

	waitFor(t, "处理实时推送", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(got) == 1 && got[0] == "m-9"
	})
	waitFor(t, "回 MSG_ACK(seq)", func() bool {
		for _, a := range fs.seenAcks() {
			if a == 9 {
				return true
			}
		}
		return false
	})
}

func TestHandlerErrorKeepsCursor(t *testing.T) {
	fs := newFakeServer(t)
	fs.syncResp = func(cursor int64) syncResp {
		if cursor > 0 {
			return syncResp{NextCursor: cursor}
		}
		return syncResp{
			Messages:   []serverMessage{{Seq: 3, MsgID: "m-3", SenderID: "b", Content: "坏", MsgType: "text"}},
			NextCursor: 3,
		}
	}

	cursors := &fakeCursors{}
	c := New()
	c.Cursors = cursors
	c.Handler = func(ports.ServerMessage) error { return errors.New("磁盘满了") }
	runClient(t, c, fs.addr())

	waitFor(t, "至少发起过一次同步", func() bool { return len(fs.seenCursors()) > 0 })
	// 落库失败时游标不能前进，否则重启后这条消息永远补不回来。
	time.Sleep(100 * time.Millisecond)
	if cursors.value() != 0 {
		t.Fatalf("落库失败时游标不得推进，got %d", cursors.value())
	}
}
