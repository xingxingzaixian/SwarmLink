package swc

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"net"
	"strings"
	"testing"
	"time"
)

// fakeAnnouncer 扮演服务端的 UDP 发现应答端。
//
// 关键点：应答从【另一个 socket】发出，源地址与探测目标地址不同
// （源 IP 不同 + 源端口不同）。这正是真实场景：客户端探测的是广播地址
// 255.255.255.255，服务端用单播回包，源地址是服务端自己的地址。
//
// 如果 Probe 退回 connected UDP socket，内核会按 (源 IP, 源端口) 过滤，
// 这个应答会被直接丢弃 → 「同网段自动发现永远超时」。
type fakeAnnouncer struct {
	srv   *net.UDPConn // 探测目标 socket（客户端把探测发到这里）
	reply *net.UDPConn // 应答来源 socket（地址与目标不同）
}

func newFakeAnnouncer(t *testing.T, replyIP string) *fakeAnnouncer {
	t.Helper()
	srv, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 0})
	if err != nil {
		t.Fatalf("监听探测端口失败: %v", err)
	}
	rep, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP(replyIP), Port: 0})
	if err != nil {
		srv.Close()
		t.Skipf("本机无法绑定 %s（127.0.0.2 通常可用）: %v", replyIP, err)
	}
	return &fakeAnnouncer{srv: srv, reply: rep}
}

func (f *fakeAnnouncer) close() {
	_ = f.srv.Close()
	_ = f.reply.Close()
}

// addr 是探测目标地址。
func (f *fakeAnnouncer) addr() string {
	return f.srv.LocalAddr().String()
}

// serve 循环应答：收到探测就回一个签名通告。
func (f *fakeAnnouncer) serve(t *testing.T, a announce) {
	t.Helper()
	go func() {
		buf := make([]byte, 64<<10)
		for {
			n, src, err := f.srv.ReadFromUDP(buf)
			if err != nil {
				return
			}
			typ, _, err := decodeUDP(buf[:n])
			if err != nil || typ != udpTypeDiscover {
				continue
			}
			out, err := encodeUDP(udpTypeAnnounce, a)
			if err != nil {
				return
			}
			if _, err := f.reply.WriteToUDP(out, src); err != nil {
				return
			}
		}
	}()
}

func signAnnounce(t *testing.T, a announce) announce {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("生成密钥失败: %v", err)
	}
	a.PublicKey = base64.StdEncoding.EncodeToString(pub)
	a.Sig = base64.StdEncoding.EncodeToString(ed25519.Sign(priv, a.signingBytes()))
	return a
}

// TestProbeAcceptsReplyFromDifferentSourceAddress 是本次线上故障的回归测试。
//
// 故障现象：同网段填了发现地址却探测不到服务端，而手填 TCP 地址一切正常。
// 根因：客户端用 connected UDP socket 探测，只接受「来自目标地址」的报文；
// 服务端是单播应答，源地址与目标不一致 → 被内核丢弃。
//
// 这个用例在旧实现下必然超时失败，在新实现下必须成功。
func TestProbeAcceptsReplyFromDifferentSourceAddress(t *testing.T) {
	f := newFakeAnnouncer(t, "127.0.0.2")
	defer f.close()

	a := signAnnounce(t, announce{
		ServerID:     "sid-1",
		Name:         "蜂群服务端",
		TCPPort:      9443,
		Edition:      "trial",
		Fingerprint:  "20:80:B5:38",
		ProtoVersion: 1,
		TS:           time.Now().Unix(),
	})
	f.serve(t, a)

	c := New()
	c.ProbeTimeout = 2 * time.Second
	ep, err := c.Probe(context.Background(), f.addr())
	if err != nil {
		t.Fatalf("Probe 失败：应答源地址与探测目标不同也必须收到：%v", err)
	}
	// 通告没写 IP 时，地址取「应答的来源地址」—— 目标可能是广播地址，毫无意义。
	if ep.Addr != "127.0.0.2:9443" {
		t.Fatalf("端点地址错误：want 127.0.0.2:9443, got %s", ep.Addr)
	}
	if ep.Name != "蜂群服务端" || ep.Fingerprint != "20:80:B5:38" || ep.ServerID != "sid-1" {
		t.Fatalf("通告字段解析错误：%+v", ep)
	}
}

// TestProbePrefersAnnounceIP 通告里显式写了 IP 时以它为准。
func TestProbePrefersAnnounceIP(t *testing.T) {
	f := newFakeAnnouncer(t, "127.0.0.2")
	defer f.close()

	a := signAnnounce(t, announce{
		ServerID:    "sid-2",
		Name:        "蜂群服务端",
		IP:          "10.0.0.9",
		TCPPort:     9443,
		Fingerprint: "AA:BB",
	})
	f.serve(t, a)

	c := New()
	c.ProbeTimeout = 2 * time.Second
	ep, err := c.Probe(context.Background(), f.addr())
	if err != nil {
		t.Fatalf("Probe 失败: %v", err)
	}
	if ep.Addr != "10.0.0.9:9443" {
		t.Fatalf("端点地址错误：want 10.0.0.9:9443, got %s", ep.Addr)
	}
}

// TestProbeRejectsMismatchedFingerprint 固定指纹时不符必须拒绝（C-10）。
func TestProbeRejectsMismatchedFingerprint(t *testing.T) {
	f := newFakeAnnouncer(t, "127.0.0.2")
	defer f.close()

	a := signAnnounce(t, announce{
		ServerID:    "sid-3",
		Name:        "蜂群服务端",
		TCPPort:     9443,
		Fingerprint: "20:80:B5:38",
	})
	f.serve(t, a)

	c := New()
	c.ProbeTimeout = 2 * time.Second
	c.ExpectFingerprint = func() string { return "00:00:00" }
	_, err := c.Probe(context.Background(), f.addr())
	if err == nil || !strings.Contains(err.Error(), "指纹不匹配") {
		t.Fatalf("指纹不匹配必须报错，err=%v", err)
	}
}

// TestProbeTimeoutWhenNoServer 网段里没有服务端是常态：超时即失败，不重试。
func TestProbeTimeoutWhenNoServer(t *testing.T) {
	c := New()
	c.ProbeTimeout = 200 * time.Millisecond
	_, err := c.Probe(context.Background(), "127.0.0.1:9")
	if err == nil {
		t.Fatal("没有服务端时 Probe 必须返回错误")
	}
	if !strings.Contains(err.Error(), "no server at") {
		t.Fatalf("错误信息应说明「网段里没有服务端」，err=%v", err)
	}
}

// TestProbeRejectsBadAddress 地址非法时快速失败。
func TestProbeRejectsBadAddress(t *testing.T) {
	c := New()
	c.ProbeTimeout = 200 * time.Millisecond
	for _, addr := range []string{"", "127.0.0.1", "127.0.0.1:notaport", "notanip:9555"} {
		if _, err := c.Probe(context.Background(), addr); err == nil {
			t.Fatalf("地址 %q 非法时必须报错", addr)
		}
	}
}
