package swc

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"net"
	"testing"
	"time"

	"github.com/swarmlink/swarmlink/internal/domain/ports"
)

func TestFrameRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	payload := []byte(`{"ok":true}`)
	if err := WriteFrame(&buf, TypeHello, payload); err != nil {
		t.Fatal(err)
	}
	f, err := ReadFrame(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if f.Type != TypeHello || !bytes.Equal(f.Payload, payload) {
		t.Fatalf("frame = %+v", f)
	}
}

func TestFrameRejectsBadMagic(t *testing.T) {
	raw := []byte("SL\x02\x00\x01\x00\x00\x00\x00\x00")
	if _, err := ReadFrame(bytes.NewReader(raw)); err != ErrBadFrame {
		t.Fatalf("want ErrBadFrame, got %v", err)
	}
}

func TestFrameRejectsOversize(t *testing.T) {
	raw := []byte{'S', 'W', 'C', '1', TypeHello, 0, 0xff, 0xff, 0xff, 0xff}
	if _, err := ReadFrame(bytes.NewReader(raw)); err == nil {
		t.Fatal("oversized frame must be rejected")
	}
}

func TestProbeVerifiesSignature(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	serve := func(a announce) {
		go func() {
			buf := make([]byte, 4096)
			n, from, err := conn.ReadFromUDP(buf)
			if err != nil {
				return
			}
			if typ, _, derr := decodeUDP(buf[:n]); derr != nil || typ != udpTypeDiscover {
				return
			}
			raw, _ := encodeUDP(udpTypeAnnounce, a)
			_, _ = conn.WriteToUDP(raw, from)
		}()
	}

	base := announce{
		ServerID: "sid", Name: "测试服务端", IP: "127.0.0.1", TCPPort: 9443,
		Edition: "trial", Fingerprint: "AA:BB", ProtoVersion: 1, TS: 1,
		PublicKey: base64.StdEncoding.EncodeToString(pub),
	}
	base.Sig = base64.StdEncoding.EncodeToString(ed25519.Sign(priv, base.signingBytes()))
	serve(base)

	c := &Client{ProbeTimeout: 500 * time.Millisecond}
	ep, err := c.Probe(t.Context(), conn.LocalAddr().String())
	if err != nil {
		t.Fatal(err)
	}
	if ep.Addr != "127.0.0.1:9443" || ep.Name != "测试服务端" || ep.ServerID != "sid" {
		t.Fatalf("endpoint = %+v", ep)
	}

	// 篡改名称后签名必须失效：不能把冒充者当成服务端。
	bad := base
	bad.Name = "冒充者"
	serve(bad)
	if _, err := c.Probe(t.Context(), conn.LocalAddr().String()); err == nil {
		t.Fatal("tampered announce must be rejected")
	}
}

var _ ports.PresenceReporter = (*Client)(nil)
