package swc

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/swarmlink/swarmlink/internal/domain/ports"
)

// C-05 的适配器用例：用假 TCP 服务端验三件事
//  1. 名册 / 扇出请求能与应答正确配对；
//  2. 会话建立后按 Groups() 自动订阅（重连后订阅不能丢）；
//  3. 服务端的 ERROR 帧不会把连接打断 —— 否则「群还没同步名册就订阅」
//     会变成 404 → 断连 → 重连 → 再 404 的死循环。
func TestGroupRelayHandshakeAndPush(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	subs := make(chan string, 8)
	rosters := make(chan groupMembersSet, 4)
	sends := make(chan groupSend, 4)
	serverErr := make(chan error, 1)

	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		for {
			f, err := ReadFrame(conn)
			if err != nil {
				serverErr <- err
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

				// 握手刚完成就推两帧错开的群消息，中间夹一个 ERROR：
				// 第二帧能到达就证明 ERROR 没有把会话打断。
				push := func(msgID string, seq int64) {
					payload, _ := encode(groupMsg{
						GroupID: "g-1", MsgID: msgID, SenderID: "peer-1",
						Content: "推送", MsgType: "text", SentAt: 1, Seq: seq,
					})
					_ = WriteFrame(conn, TypeGroupMsg, payload)
				}
				push("m-1", 1)
				errPayload, _ := encode(errorPayload{Code: 404, Message: "群不存在或尚未同步名册"})
				_ = WriteFrame(conn, TypeError, errPayload)
				push("m-2", 2)
			case TypeGroupSub:
				var s groupSub
				_ = decode(f.Payload, &s)
				subs <- s.GroupID
			case TypeGroupMembersSet:
				var r groupMembersSet
				_ = decode(f.Payload, &r)
				rosters <- r
				payload, _ := encode(groupMembersAck{OK: true, GroupID: r.GroupID, MemberCount: len(r.Members)})
				_ = WriteFrame(conn, TypeGroupMembersAck, payload)
			case TypeGroupSend:
				var m groupSend
				_ = decode(f.Payload, &m)
				sends <- m
				payload, _ := encode(groupSendAck{MsgID: m.MsgID, OK: true, Delivered: 2, Stored: 1})
				_ = WriteFrame(conn, TypeGroupSendAck, payload)
			case TypeMsgAck:
				// 群消息落库后的游标确认，忽略即可。
			case TypeBye:
				return
			}
		}
	}()

	inbound := make(chan ports.ServerMessage, 4)
	c := New()
	c.Groups = func() []string { return []string{"g-1", "g-2"} }
	c.Handler = func(sm ports.ServerMessage) error {
		inbound <- sm
		return nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runErr := make(chan error, 1)
	go func() {
		runErr <- c.Run(ctx, ports.ServerEndpoint{Addr: ln.Addr().String()},
			ports.PresenceInfo{ClientID: "c1"}, "", 50*time.Millisecond)
	}()

	// 自动订阅：两个群都要在会话建立后立刻订阅。
	got := map[string]bool{}
	for len(got) < 2 {
		select {
		case id := <-subs:
			got[id] = true
		case <-time.After(2 * time.Second):
			t.Fatalf("等待自动订阅超时，已收到 %v", got)
		}
	}
	if !got["g-1"] || !got["g-2"] {
		t.Fatalf("自动订阅的群不对：%v", got)
	}

	res, err := c.SetMembers(context.Background(), ports.GroupRoster{
		GroupID: "g-1", Name: "跨网段群", Members: []string{"me", "peer-1"},
	})
	if err != nil {
		t.Fatalf("SetMembers: %v", err)
	}
	if !res.OK || res.MemberCount != 2 {
		t.Fatalf("名册应答不对：%+v", res)
	}
	select {
	case r := <-rosters:
		if r.GroupID != "g-1" || r.Name != "跨网段群" || len(r.Members) != 2 {
			t.Fatalf("服务端收到的名册不对：%+v", r)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("等待 GROUP_MEMBERS_SET 超时")
	}

	sent, err := c.SendGroup(context.Background(), ports.GroupOutbound{
		GroupID: "g-1", MsgID: "m-send-1", Content: "跨网段", MsgType: "text", SentAt: 99,
	})
	if err != nil {
		t.Fatalf("SendGroup: %v", err)
	}
	if !sent.OK || sent.Delivered != 2 || sent.Stored != 1 {
		t.Fatalf("扇出应答不对：%+v", sent)
	}
	select {
	case m := <-sends:
		if m.GroupID != "g-1" || m.MsgID != "m-send-1" || m.Content != "跨网段" {
			t.Fatalf("服务端收到的群消息不对：%+v", m)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("等待 GROUP_SEND 超时")
	}

	// 两条推送都要到（第二条在 ERROR 帧之后），且 group_id 要落成 conv_id。
	for _, want := range []string{"m-1", "m-2"} {
		select {
		case sm := <-inbound:
			if sm.MsgID != want || sm.GroupID != "g-1" || sm.ConvID != "g-1" {
				t.Fatalf("收到 %+v，期望 msg_id=%s group_id=g-1", sm, want)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("等待 GROUP_MSG %s 超时（ERROR 帧可能把连接打断了）", want)
		}
	}

	cancel()
	select {
	case err := <-runErr:
		if err != nil {
			t.Fatalf("ctx 取消应正常退出，err=%v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Run 未在 ctx 取消后退出")
	}
	select {
	case err := <-serverErr:
		// 服务端在客户端关闭后读失败是正常的；这里只防止「被 ERROR 主动断开」。
		t.Logf("假服务端结束：%v", err)
	default:
	}
}

// 未连接时三个写操作都要立刻失败，而不是干等超时：
// 群消息有 P2P 兜底，卡在这里只会让发送协程排队。
func TestGroupRelayNotConnectedFailsFast(t *testing.T) {
	c := New()
	if _, err := c.SetMembers(context.Background(), ports.GroupRoster{GroupID: "g"}); err == nil {
		t.Fatal("未连接时 SetMembers 应报错")
	}
	if err := c.Subscribe(context.Background(), "g"); err == nil {
		t.Fatal("未连接时 Subscribe 应报错")
	}
	if _, err := c.SendGroup(context.Background(), ports.GroupOutbound{GroupID: "g", MsgID: "m"}); err == nil {
		t.Fatal("未连接时 SendGroup 应报错")
	}
}
