package swc

import (
	"context"
	"encoding/binary"
	"net"
	"testing"
	"time"

	"github.com/swarmlink/swarmlink/internal/domain/ports"
)

// C-06 / C-09 的适配器用例：
//  1. 中继的受理应答要与 transfer_id 对得上（配对错就等于把 A 的应答给了 B）；
//  2. RELAY_DATA 是裸载荷：[2B idLen][transfer_id][data]，服务端原样转发；
//  3. 服务端推来的中继事件（open/data/close）要还原成结构化事件；
//  4. 目录请求要拿到并交给回调。
func TestRelayAndPeerListOverServer(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	type opened struct {
		transferID string
		to         string
		fileName   string
		fileSize   int64
	}
	openReqs := make(chan opened, 4)
	rawData := make(chan []byte, 8)
	closed := make(chan relayClose, 4)

	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		for {
			f, err := ReadFrame(conn)
			if err != nil {
				return
			}
			switch f.Type {
			case TypeHello:
				payload, _ := encode(helloAck{ServerID: "sid", ProtoVersion: 1})
				_ = WriteFrame(conn, TypeHelloAck, payload)
			case TypeAuth:
				payload, _ := encode(authAck{OK: true})
				_ = WriteFrame(conn, TypeAuthAck, payload)
			case TypePresenceReg:
				payload, _ := encode(presenceAck{OK: true})
				_ = WriteFrame(conn, TypePresenceAck, payload)
			case TypeRelayOpen:
				var r relayOpen
				_ = decode(f.Payload, &r)
				openReqs <- opened{r.TransferID, r.To, r.FileName, r.FileSize}
				payload, _ := encode(relayOpenAck{TransferID: r.TransferID, OK: true})
				_ = WriteFrame(conn, TypeRelayOpenAck, payload)
			case TypeRelayData:
				rawData <- append([]byte(nil), f.Payload...)
			case TypeRelayClose:
				var r relayClose
				_ = decode(f.Payload, &r)
				closed <- r
			case TypePeerListReq:
				payload, _ := encode(peerListResp{Peers: []peerListEntry{
					{ClientID: "peer-a", Nickname: "甲", Addr: "10.0.0.2:1234", Enhanced: true},
					{ClientID: "peer-b", Nickname: "乙", Addr: "10.0.0.3:1234"},
				}})
				_ = WriteFrame(conn, TypePeerListResp, payload)

				// 顺手推一条中继给客户端（接收侧路径）。
				push, _ := encode(relayOpen{
					TransferID: "job-1", To: "peer-a", FileName: "a.bin", FileSize: 42,
				})
				_ = WriteFrame(conn, TypeRelayOpen, push)
				inner := make([]byte, 0, 2)
				inner = append(inner, 'h', 'i')
				raw := make([]byte, 0, 2+len("job-1")+len(inner))
				var l [2]byte
				binary.BigEndian.PutUint16(l[:], uint16(len("job-1")))
				raw = append(raw, l[:]...)
				raw = append(raw, "job-1"...)
				raw = append(raw, inner...)
				_ = WriteFrame(conn, TypeRelayData, raw)
				cls, _ := encode(relayClose{TransferID: "job-1", Reason: "对方取消"})
				_ = WriteFrame(conn, TypeRelayClose, cls)
			case TypeBye:
				return
			}
		}
	}()

	events := make(chan ports.RelayEvent, 8)
	peers := make(chan []ports.ServerPeer, 2)

	c := New()
	c.OnRelay = func(ev ports.RelayEvent) { events <- ev }
	c.OnPeers = func(p []ports.ServerPeer) { peers <- p }

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runErr := make(chan error, 1)
	go func() {
		runErr <- c.Run(ctx, ports.ServerEndpoint{Addr: ln.Addr().String()},
			ports.PresenceInfo{ClientID: "c1"}, "", 50*time.Millisecond)
	}()

	// 目录：客户端连上后自动请求一次。
	select {
	case got := <-peers:
		if len(got) != 2 || got[0].ClientID != "peer-a" || !got[0].Enhanced {
			t.Fatalf("目录内容不对：%+v", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("等待服务端目录超时")
	}

	// 中继申请：应答要与 transfer_id 配对。
	res, err := c.OpenRelay(context.Background(), ports.RelayOpenRequest{
		TransferID: "job-9", To: "peer-a", FileName: "b.bin", FileSize: 7,
	})
	if err != nil {
		t.Fatalf("OpenRelay: %v", err)
	}
	if !res.OK {
		t.Fatalf("中继未被受理：%+v", res)
	}
	select {
	case o := <-openReqs:
		if o.transferID != "job-9" || o.to != "peer-a" || o.fileName != "b.bin" || o.fileSize != 7 {
			t.Fatalf("服务端收到的中继请求不对：%+v", o)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("等待 RELAY_OPEN 超时")
	}

	// 中继数据：裸载荷的 id 前缀由适配器加/剥。
	if err := c.SendRelayData(context.Background(), "job-9", []byte("hello")); err != nil {
		t.Fatalf("SendRelayData: %v", err)
	}
	select {
	case raw := <-rawData:
		id, data, err := decodeRelayData(raw)
		if err != nil {
			t.Fatalf("中继数据格式不对: %v", err)
		}
		if id != "job-9" || string(data) != "hello" {
			t.Fatalf("中继数据内容不对：id=%q data=%q", id, data)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("等待 RELAY_DATA 超时")
	}

	// 入站事件：open / data / close。
	ev := <-events
	if ev.Kind != ports.RelayEventOpen || ev.TransferID != "job-1" || ev.From != "peer-a" {
		t.Fatalf("中继 open 事件不对：%+v", ev)
	}
	ev = <-events
	if ev.Kind != ports.RelayEventData || ev.TransferID != "job-1" || string(ev.Data) != "hi" {
		t.Fatalf("中继 data 事件不对：%+v", ev)
	}
	ev = <-events
	if ev.Kind != ports.RelayEventClose || ev.TransferID != "job-1" || ev.Reason != "对方取消" {
		t.Fatalf("中继 close 事件不对：%+v", ev)
	}

	if err := c.CloseRelay(context.Background(), "job-9", "发完了"); err != nil {
		t.Fatalf("CloseRelay: %v", err)
	}
	select {
	case r := <-closed:
		if r.TransferID != "job-9" {
			t.Fatalf("服务端收到的关闭帧不对：%+v", r)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("等待 RELAY_CLOSE 超时")
	}

	cancel()
	select {
	case err := <-runErr:
		if err != nil {
			t.Fatalf("ctx 取消应正常退出，err=%v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Run 未退出")
	}
}

// 未连接时中继操作必须立刻失败（发送协程不该干等超时）。
func TestRelayNotConnectedFailsFast(t *testing.T) {
	c := New()
	if _, err := c.OpenRelay(context.Background(), ports.RelayOpenRequest{
		TransferID: "j", To: "p",
	}); err == nil {
		t.Fatal("未连接时 OpenRelay 应报错")
	}
	if err := c.SendRelayData(context.Background(), "j", []byte("x")); err == nil {
		t.Fatal("未连接时 SendRelayData 应报错")
	}
	if err := c.CloseRelay(context.Background(), "j", ""); err == nil {
		t.Fatal("未连接时 CloseRelay 应报错")
	}
}
