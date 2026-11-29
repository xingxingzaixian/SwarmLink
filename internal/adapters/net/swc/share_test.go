package swc

import (
	"context"
	"net"
	"sync"
	"testing"

	"github.com/swarmlink/swarmlink/internal/domain/ports"
)

// C-02 的协议层用例：重点不是「能发出去」，而是
//   1. 发布必须是 replace=true（否则服务端删不掉已删除的文件）；
//   2. 服务端的 reason / share 对象字段解析正确（两套协议同名不同形）；
//   3. 分页参数原样传递，Total 能驱动翻页。

func TestSharePublishRoundTrip(t *testing.T) {
	fs := newFakeServer(t)
	var mu sync.Mutex
	var got sharePublish
	fs.onOther = func(conn net.Conn, typ byte, payload []byte) {
		if typ != TypeSharePublish {
			return
		}
		var p sharePublish
		_ = decode(payload, &p)
		mu.Lock()
		got = p
		mu.Unlock()
		ack, _ := encode(sharePublishAck{
			OK: true, ShareID: p.ShareID, ItemCount: len(p.Items), TotalSize: 42,
		})
		_ = WriteFrame(conn, TypeSharePublishAck, ack)
	}

	c := New()
	runClient(t, c, fs.addr())
	waitFor(t, "连接建立", c.Connected)

	res, err := c.PublishShare(context.Background(), "share-1", "项目资料", "all", []ports.ServerShareItem{
		{Path: "a.txt", Name: "a.txt", Size: 10},
		{Path: "empty", Name: "empty", IsDir: true},
	})
	if err != nil {
		t.Fatalf("PublishShare: %v", err)
	}
	if !res.OK || res.ItemCount != 2 || res.TotalSize != 42 {
		t.Fatalf("应答：%+v", res)
	}

	mu.Lock()
	defer mu.Unlock()
	if !got.Replace {
		t.Error("发布必须是 replace=true：增量发布删不掉服务端已删除的文件")
	}
	if got.ShareID != "share-1" || got.Name != "项目资料" || got.Visibility != "all" {
		t.Errorf("请求体：%+v", got)
	}
	if len(got.Items) != 2 || !got.Items[1].IsDir {
		t.Errorf("条目透传错误：%+v", got.Items)
	}
}

func TestSharePublishRejectionIsNotError(t *testing.T) {
	fs := newFakeServer(t)
	fs.onOther = func(conn net.Conn, typ byte, payload []byte) {
		if typ != TypeSharePublish {
			return
		}
		ack, _ := encode(sharePublishAck{OK: false, Reason: "已达信息托管条目上限", ShareID: "s1"})
		_ = WriteFrame(conn, TypeSharePublishAck, ack)
	}

	c := New()
	runClient(t, c, fs.addr())
	waitFor(t, "连接建立", c.Connected)

	res, err := c.PublishShare(context.Background(), "s1", "x", "all", nil)
	if err != nil {
		t.Fatalf("拒绝应作为业务结果返回，而不是传输错误：%v", err)
	}
	if res.OK || res.Reason == "" {
		t.Fatalf("应保留服务端拒绝原因：%+v", res)
	}
}

func TestShareListParsesServerShape(t *testing.T) {
	fs := newFakeServer(t)
	fs.onOther = func(conn net.Conn, typ byte, payload []byte) {
		if typ != TypeShareListReq {
			return
		}
		resp, _ := encode(shareListResp{Shares: []serverShare{{
			ShareID: "s1", OwnerID: "aabb", Name: "资料", Visibility: "all",
			ItemCount: 3, TotalSize: 99, UpdatedAt: 1700, OwnerOnline: true,
		}}})
		_ = WriteFrame(conn, TypeShareListResp, resp)
	}

	c := New()
	runClient(t, c, fs.addr())
	waitFor(t, "连接建立", c.Connected)

	list, err := c.ListShares(context.Background(), "")
	if err != nil {
		t.Fatalf("ListShares: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("条数 = %d", len(list))
	}
	got := list[0]
	if got.ShareID != "s1" || got.OwnerID != "aabb" || got.Name != "资料" ||
		got.Visibility != "all" || got.ItemCount != 3 || got.TotalSize != 99 ||
		got.UpdatedAt != 1700 || !got.OwnerOnline {
		t.Fatalf("字段映射错误：%+v", got)
	}
}

func TestShareItemsPaging(t *testing.T) {
	fs := newFakeServer(t)
	var mu sync.Mutex
	var gotReq shareIndexReq
	fs.onOther = func(conn net.Conn, typ byte, payload []byte) {
		if typ != TypeShareIndexReq {
			return
		}
		var req shareIndexReq
		_ = decode(payload, &req)
		mu.Lock()
		gotReq = req
		mu.Unlock()
		resp, _ := encode(shareIndexResp{
			OK: true, ShareID: req.ShareID, Offset: req.Offset, Total: 1200,
			Share: serverShare{ShareID: req.ShareID, Name: "大目录", Visibility: "all"},
			Items: []shareItem{{Path: "a.txt", Name: "a.txt", Size: 1}},
		})
		_ = WriteFrame(conn, TypeShareIndexResp, resp)
	}

	c := New()
	runClient(t, c, fs.addr())
	waitFor(t, "连接建立", c.Connected)

	page, err := c.ShareItems(context.Background(), "s1", 500, 0)
	if err != nil {
		t.Fatalf("ShareItems: %v", err)
	}
	if page.Total != 1200 || page.Offset != 500 || len(page.Items) != 1 {
		t.Fatalf("分页结果：%+v", page)
	}
	if page.Share.Name != "大目录" {
		t.Errorf("share 对象未解析：%+v", page.Share)
	}

	mu.Lock()
	defer mu.Unlock()
	if gotReq.Offset != 500 || gotReq.Limit != sharePageLimit {
		t.Errorf("请求分页参数：%+v", gotReq)
	}
}

func TestShareIndexRejectionCarriesReason(t *testing.T) {
	fs := newFakeServer(t)
	fs.onOther = func(conn net.Conn, typ byte, payload []byte) {
		if typ != TypeShareIndexReq {
			return
		}
		resp, _ := encode(shareIndexResp{OK: false, Reason: "该共享为私有，无权浏览", ShareID: "s1"})
		_ = WriteFrame(conn, TypeShareIndexResp, resp)
	}

	c := New()
	runClient(t, c, fs.addr())
	waitFor(t, "连接建立", c.Connected)

	if _, err := c.ShareItems(context.Background(), "s1", 0, 10); err == nil {
		t.Fatal("服务端拒绝时必须有错误")
	}
}

func TestShareRemoveRoundTrip(t *testing.T) {
	fs := newFakeServer(t)
	var mu sync.Mutex
	removed := ""
	fs.onOther = func(conn net.Conn, typ byte, payload []byte) {
		if typ != TypeShareRemove {
			return
		}
		var req shareRemove
		_ = decode(payload, &req)
		mu.Lock()
		removed = req.ShareID
		mu.Unlock()
		ack, _ := encode(shareRemoveAck{OK: true})
		_ = WriteFrame(conn, TypeShareRemoveAck, ack)
	}

	c := New()
	runClient(t, c, fs.addr())
	waitFor(t, "连接建立", c.Connected)

	if err := c.RemoveShare(context.Background(), "s9"); err != nil {
		t.Fatalf("RemoveShare: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if removed != "s9" {
		t.Fatalf("服务端收到的 share_id = %q", removed)
	}
}

func TestShareRequiresConnection(t *testing.T) {
	c := New()
	if _, err := c.PublishShare(context.Background(), "s1", "x", "all", nil); err == nil {
		t.Fatal("未连接时发布应失败")
	}
	if _, err := c.ListShares(context.Background(), ""); err == nil {
		t.Fatal("未连接时拉清单应失败")
	}
}
