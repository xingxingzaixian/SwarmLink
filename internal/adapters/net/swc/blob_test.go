package swc

import (
	"context"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/swarmlink/swarmlink/internal/domain/ports"
)

// C-03/C-04 的协议层用例：上传是「无逐块应答」的裸字节流，
// 下载是「HEAD + 若干 DATA + END」的推流 —— 两者都不能用 JSON 帧模拟。

func testHash() string { return strings.Repeat("a", 64) }

func TestBlobUploadFlow(t *testing.T) {
	fs := newFakeServer(t)
	var mu sync.Mutex
	var gotInit blobInit
	var gotData []byte
	var gotFinish blobFinish

	fs.onOther = func(conn net.Conn, typ byte, payload []byte) {
		switch typ {
		case TypeBlobInit:
			var req blobInit
			_ = decode(payload, &req)
			mu.Lock()
			gotInit = req
			mu.Unlock()
			ack, _ := encode(blobInitAck{
				Status: ports.BlobStatusNeed, RefID: "ref-1",
				Hash: req.Hash, Size: req.Size, Used: 0, Quota: 4096,
			})
			_ = WriteFrame(conn, TypeBlobInitAck, ack)
		case TypeBlobChunk:
			mu.Lock()
			gotData = append(gotData, payload...)
			mu.Unlock()
		case TypeBlobFinish:
			var req blobFinish
			_ = decode(payload, &req)
			mu.Lock()
			gotFinish = req
			mu.Unlock()
			ack, _ := encode(blobFinishAck{OK: true, RefID: req.RefID, Used: 11, Quota: 4096})
			_ = WriteFrame(conn, TypeBlobFinishAck, ack)
		}
	}

	c := New()
	runClient(t, c, fs.addr())
	waitFor(t, "连接建立", c.Connected)

	hash := testHash()
	res, err := c.Init(context.Background(), ports.BlobInitRequest{
		ShareID: "s1", Path: "a.txt", Name: "a.txt", Hash: hash, Size: 11,
	})
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	if res.Status != ports.BlobStatusNeed || res.RefID != "ref-1" {
		t.Fatalf("Init 应答：%+v", res)
	}

	if err := c.AppendChunk(context.Background(), []byte("hello ")); err != nil {
		t.Fatalf("AppendChunk: %v", err)
	}
	if err := c.AppendChunk(context.Background(), []byte("world")); err != nil {
		t.Fatalf("AppendChunk: %v", err)
	}

	fin, err := c.Finish(context.Background(), hash, res.RefID)
	if err != nil {
		t.Fatalf("Finish: %v", err)
	}
	if !fin.OK {
		t.Fatalf("Finish 应答：%+v", fin)
	}

	mu.Lock()
	defer mu.Unlock()
	if gotInit.ShareID != "s1" || gotInit.Path != "a.txt" || gotInit.Hash != hash {
		t.Errorf("INIT 请求体：%+v", gotInit)
	}
	if string(gotData) != "hello world" {
		t.Errorf("服务端收到 %q", string(gotData))
	}
	if gotFinish.Hash != hash || gotFinish.RefID != "ref-1" {
		t.Errorf("FINISH 请求体：%+v", gotFinish)
	}
}

func TestBlobDownloadStreams(t *testing.T) {
	fs := newFakeServer(t)
	fs.onOther = func(conn net.Conn, typ byte, payload []byte) {
		if typ != TypeBlobGet {
			return
		}
		var req blobGet
		_ = decode(payload, &req)
		head, _ := encode(blobGetHead{
			OK: true, RefID: "ref-1", Hash: req.Hash, Size: 11,
			Name: "a.txt", ChunkSize: 1 << 20,
		})
		_ = WriteFrame(conn, TypeBlobGetHead, head)
		_ = WriteFrame(conn, TypeBlobData, []byte("hello "))
		_ = WriteFrame(conn, TypeBlobData, []byte("world"))
		end, _ := encode(blobGetEnd{RefID: "ref-1", Bytes: 11})
		_ = WriteFrame(conn, TypeBlobGetEnd, end)
	}

	c := New()
	runClient(t, c, fs.addr())
	waitFor(t, "连接建立", c.Connected)

	r, err := c.Open(context.Background(), testHash())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if r.Head().Size != 11 || r.Head().Name != "a.txt" {
		t.Errorf("HEAD：%+v", r.Head())
	}
	data, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if string(data) != "hello world" {
		t.Fatalf("内容 = %q", string(data))
	}
	// 读完后应能立刻开始下一份下载（getMu 已释放）。
	if _, err := c.Open(context.Background(), testHash()); err != nil && err != ErrNotConnected {
		t.Fatalf("第二次 Open 失败，说明第一份没释放下载流: %v", err)
	}
}

func TestBlobDownloadRejected(t *testing.T) {
	fs := newFakeServer(t)
	fs.onOther = func(conn net.Conn, typ byte, payload []byte) {
		if typ != TypeBlobGet {
			return
		}
		head, _ := encode(blobGetHead{OK: false, Reason: "内容不存在、未托管或无权下载"})
		_ = WriteFrame(conn, TypeBlobGetHead, head)
	}

	c := New()
	runClient(t, c, fs.addr())
	waitFor(t, "连接建立", c.Connected)

	if _, err := c.Open(context.Background(), testHash()); err == nil {
		t.Fatal("服务端拒绝时 Open 必须返回错误")
	}
}

func TestBlobUsage(t *testing.T) {
	fs := newFakeServer(t)
	fs.onOther = func(conn net.Conn, typ byte, payload []byte) {
		if typ != TypeBlobUsageReq {
			return
		}
		resp, _ := encode(blobUsageResp{Used: 1024, Quota: 4096, RefCount: 2, BlobCount: 1})
		_ = WriteFrame(conn, TypeBlobUsageResp, resp)
	}

	c := New()
	runClient(t, c, fs.addr())
	waitFor(t, "连接建立", c.Connected)

	u, err := c.Usage(context.Background())
	if err != nil {
		t.Fatalf("Usage: %v", err)
	}
	if u.Used != 1024 || u.Quota != 4096 || u.RefCount != 2 {
		t.Fatalf("用量：%+v", u)
	}
}

func TestBlobRequiresConnection(t *testing.T) {
	c := New()
	if _, err := c.Init(context.Background(), ports.BlobInitRequest{Hash: testHash()}); err == nil {
		t.Fatal("未连接时 Init 应失败")
	}
	if _, err := c.Open(context.Background(), testHash()); err == nil {
		t.Fatal("未连接时 Open 应失败")
	}
}

func TestBlobChunkSizeGuard(t *testing.T) {
	c := New()
	if err := c.AppendChunk(context.Background(), make([]byte, blobChunkSize+1)); err == nil {
		t.Fatal("超过单块上限必须拒绝，否则服务端帧上限会直接断连")
	}
	_ = time.Now()
}
