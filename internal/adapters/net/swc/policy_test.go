package swc

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/swarmlink/swarmlink/internal/domain/ports"
)

// C-07 的适配器用例：
//  1. HELLO_ACK / AUTH_ACK 里的 policy / license 必须真的送到应用层；
//  2. 鉴权被拒要包装成 ports 的哨兵（应用层据此走长退避），
//     并且原因里要带上「该改哪个开关」的提示。
func TestPolicyFromHandshakeReachesApp(t *testing.T) {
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
		for {
			f, err := ReadFrame(conn)
			if err != nil {
				return
			}
			switch f.Type {
			case TypeHello:
				payload, _ := encode(helloAck{
					ServerID: "sid", ServerName: "增强服务", ProtoVersion: 1,
					Fingerprint: "fp",
					Policy:      &serverPolicy{MaxFileSize: 1024, InfoItemLimit: 7},
				})
				_ = WriteFrame(conn, TypeHelloAck, payload)
			case TypeAuth:
				payload, _ := encode(authAck{
					OK:      true,
					License: &serverLicense{Edition: "enterprise", Valid: true},
					Policy:  &serverPolicy{MaxFileSize: 2048},
				})
				_ = WriteFrame(conn, TypeAuthAck, payload)
			case TypePresenceReg:
				payload, _ := encode(presenceAck{OK: true})
				_ = WriteFrame(conn, TypePresenceAck, payload)
			case TypeBye:
				return
			}
		}
	}()

	type info struct {
		policy  ports.ServerPolicy
		license ports.ServerLicense
	}
	got := make(chan info, 4)

	c := New()
	c.OnInfo = func(p ports.ServerPolicy, l ports.ServerLicense) {
		got <- info{policy: p, license: l}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runErr := make(chan error, 1)
	go func() {
		runErr <- c.Run(ctx, ports.ServerEndpoint{Addr: ln.Addr().String()},
			ports.PresenceInfo{ClientID: "c1"}, "", 50*time.Millisecond)
	}()

	// 第一条来自 HELLO_ACK：鉴权前就能拿到，用于「被拒时给建议」。
	first := <-got
	if first.policy.MaxFileSize != 1024 || first.policy.InfoItemLimit != 7 {
		t.Fatalf("HELLO_ACK 的策略没送到：%+v", first.policy)
	}
	// 第二条来自 AUTH_ACK：完整快照，后到的覆盖前面的。
	second := <-got
	if second.policy.MaxFileSize != 2048 || !second.license.Valid ||
		second.license.Edition != "enterprise" {
		t.Fatalf("AUTH_ACK 的策略/授权没送到：%+v %+v", second.policy, second.license)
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

// 鉴权被拒：错误必须能被 errors.Is 识别，并带上可执行的提示。
func TestAuthRejectedWrapsSentinelAndHint(t *testing.T) {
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
				// 服务端要求 TLS，而客户端没开 → 拒绝原因应给出这条建议。
				payload, _ := encode(authAck{
					OK:     false,
					Reason: "token 无效",
					Policy: &serverPolicy{RequireTLS: true, AllowAnonymous: false},
				})
				_ = WriteFrame(conn, TypeAuthAck, payload)
			}
		}
	}()

	c := New()
	err = c.Run(context.Background(), ports.ServerEndpoint{Addr: ln.Addr().String()},
		ports.PresenceInfo{ClientID: "c1"}, "", 50*time.Millisecond)
	if err == nil {
		t.Fatal("鉴权被拒必须返回错误")
	}
	if !errors.Is(err, ports.ErrServerAuthRejected) {
		t.Fatalf("错误必须包装 ErrServerAuthRejected：%v", err)
	}
	if !strings.Contains(err.Error(), "TLS") {
		t.Fatalf("提示应指出 TLS 要求：%v", err)
	}
}
