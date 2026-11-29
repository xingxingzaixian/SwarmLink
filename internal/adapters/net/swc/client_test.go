package swc

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/swarmlink/swarmlink/internal/domain/ports"
)

// fakeServer 只实现握手四步：HELLO → AUTH → PRESENCE，然后保持连接。
func TestRunHandshakeOrderAndBye(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	seen := make(chan string, 8)
	bye := make(chan struct{})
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
				seen <- "hello"
				payload, _ := encode(helloAck{ServerID: "sid", ServerName: "fake", ProtoVersion: 1})
				_ = WriteFrame(conn, TypeHelloAck, payload)
			case TypeAuth:
				seen <- "auth"
				payload, _ := encode(authAck{OK: true, UserID: "u1"})
				_ = WriteFrame(conn, TypeAuthAck, payload)
			case TypePresenceReg:
				seen <- "presence"
				payload, _ := encode(presenceAck{OK: true})
				_ = WriteFrame(conn, TypePresenceAck, payload)
			case TypeBye:
				close(bye)
				return
			}
		}
	}()

	c := New()
	ctx, cancel := context.WithCancel(context.Background())
	runErr := make(chan error, 1)
	go func() {
		runErr <- c.Run(ctx, ports.ServerEndpoint{Addr: ln.Addr().String()},
			ports.PresenceInfo{ClientID: "c1", Nickname: "小蜂", Version: "0.1.7"},
			"", 20*time.Millisecond)
	}()

	for _, want := range []string{"hello", "auth", "presence"} {
		select {
		case got := <-seen:
			if got != want {
				t.Fatalf("握手顺序错误：want %s, got %s", want, got)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("等待 %s 超时", want)
		}
	}

	cancel()
	select {
	case err := <-runErr:
		if err != nil {
			t.Fatalf("ctx 取消应正常退出，err=%v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run 未在 ctx 取消后退出")
	}
	select {
	case <-bye:
	case <-time.After(time.Second):
		t.Fatal("退出时应发送 BYE")
	}
}

func TestRunRejectsAuthFailure(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		if _, err := ReadFrame(conn); err != nil {
			return
		}
		payload, _ := encode(helloAck{ServerID: "sid", ProtoVersion: 1})
		_ = WriteFrame(conn, TypeHelloAck, payload)
		if f, err := ReadFrame(conn); err == nil && f.Type == TypeAuth {
			payload, _ := encode(authAck{OK: false, Reason: "并发已满"})
			_ = WriteFrame(conn, TypeAuthAck, payload)
		}
	}()

	c := New()
	err = c.Run(context.Background(), ports.ServerEndpoint{Addr: ln.Addr().String()},
		ports.PresenceInfo{ClientID: "c1"}, "", 50*time.Millisecond)
	if err == nil {
		t.Fatal("鉴权被拒时 Run 必须返回错误")
	}
}
