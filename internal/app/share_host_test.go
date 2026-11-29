package app

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/swarmlink/swarmlink/internal/domain/peer"
	"github.com/swarmlink/swarmlink/internal/domain/ports"
	"github.com/swarmlink/swarmlink/internal/domain/share"
)

// C-02（共享索引托管）的应用层用例。
//
// 用假的 ServerShareHost 驱动，不碰网络：这里要验的是「什么时候推、
// 推什么可见性、owner 离线时从哪儿读清单」，而不是帧格式
// （那部分由 internal/adapters/net/swc 的假服务端用例覆盖）。

type fakePublish struct {
	ShareID    string
	Name       string
	Visibility string
	Items      []ports.ServerShareItem
}

type fakeShareHost struct {
	mu        sync.Mutex
	connected bool
	shares    []ports.ServerShareSummary
	items     map[string][]ports.ServerShareItem

	published  []fakePublish
	removed    []string
	pageStarts []int

	pubResult *ports.ServerSharePublishResult
	pubErr    error
}

func (f *fakeShareHost) Connected() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.connected
}

func (f *fakeShareHost) PublishShare(_ context.Context, shareID, name, visibility string, items []ports.ServerShareItem) (ports.ServerSharePublishResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.published = append(f.published, fakePublish{
		ShareID: shareID, Name: name, Visibility: visibility,
		Items: append([]ports.ServerShareItem(nil), items...),
	})
	if f.pubErr != nil {
		return ports.ServerSharePublishResult{}, f.pubErr
	}
	if f.pubResult != nil {
		return *f.pubResult, nil
	}
	return ports.ServerSharePublishResult{OK: true, ItemCount: len(items)}, nil
}

func (f *fakeShareHost) RemoveShare(_ context.Context, shareID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removed = append(f.removed, shareID)
	return nil
}

func (f *fakeShareHost) ListShares(context.Context, string) ([]ports.ServerShareSummary, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]ports.ServerShareSummary(nil), f.shares...), nil
}

func (f *fakeShareHost) ShareItems(_ context.Context, shareID string, offset, limit int) (ports.ServerSharePage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pageStarts = append(f.pageStarts, offset)
	all := f.items[shareID]
	if offset > len(all) {
		offset = len(all)
	}
	end := offset + limit
	if end > len(all) {
		end = len(all)
	}
	return ports.ServerSharePage{
		Offset: offset,
		Total:  len(all),
		Items:  append([]ports.ServerShareItem(nil), all[offset:end]...),
	}, nil
}

func (f *fakeShareHost) snapshot() ([]fakePublish, []string, []int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakePublish(nil), f.published...),
		append([]string(nil), f.removed...),
		append([]int(nil), f.pageStarts...)
}

func awaitShare(t *testing.T, what string, cond func() bool) {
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

// 发布共享后必须把整份索引推给服务端（replace=true 的语义由适配器保证）。
func TestPublishPushesIndexToServer(t *testing.T) {
	f := newShareFixture(t)
	host := &fakeShareHost{connected: true}
	f.app.SetServer(host)
	writeFile(t, filepath.Join(f.rootDir, "a.txt"), "hello")

	sh := f.publish(t, share.Visibility{Type: share.VisibilityAll})

	awaitShare(t, "托管推送", func() bool {
		pubs, _, _ := host.snapshot()
		return len(pubs) == 1
	})
	pubs, _, _ := host.snapshot()
	if pubs[0].ShareID != sh.ID {
		t.Errorf("推送的 share_id = %q，期望 %q", pubs[0].ShareID, sh.ID)
	}
	if pubs[0].Visibility != "all" {
		t.Errorf("可见性映射 = %q，期望 all", pubs[0].Visibility)
	}
	if len(pubs[0].Items) == 0 {
		t.Fatal("推送的索引为空")
	}
}

// 「指定人 / 仅群组」只能降级成 private：服务端不认识白名单，
// 反过来映射成 all 就是泄露。
func TestPublishMapsRestrictedVisibilityToPrivate(t *testing.T) {
	f := newShareFixture(t)
	host := &fakeShareHost{connected: true}
	f.app.SetServer(host)

	f.publish(t, share.Visibility{Type: share.VisibilityUsers, Allowed: []string{testPeerHex}})

	awaitShare(t, "托管推送", func() bool {
		pubs, _, _ := host.snapshot()
		return len(pubs) == 1
	})
	pubs, _, _ := host.snapshot()
	if pubs[0].Visibility != "private" {
		t.Fatalf("可见性映射 = %q，期望 private", pubs[0].Visibility)
	}
}

// 取消共享要连托管索引一起删：否则别人列表里会留一条点不开的幽灵条目。
func TestUnpublishRemovesHostedIndex(t *testing.T) {
	f := newShareFixture(t)
	host := &fakeShareHost{connected: true}
	f.app.SetServer(host)

	sh := f.publish(t, share.Visibility{Type: share.VisibilityAll})
	awaitShare(t, "首次推送", func() bool {
		pubs, _, _ := host.snapshot()
		return len(pubs) == 1
	})

	if err := f.app.Unpublish(sh.ID); err != nil {
		t.Fatalf("Unpublish: %v", err)
	}
	awaitShare(t, "取消托管", func() bool {
		_, removed, _ := host.snapshot()
		return len(removed) == 1 && removed[0] == sh.ID
	})
}

// 服务端拒绝（条目上限等）不能影响本地发布，也不能被静默吞掉。
func TestPublishRejectionKeepsLocalShare(t *testing.T) {
	f := newShareFixture(t)
	host := &fakeShareHost{
		connected: true,
		pubResult: &ports.ServerSharePublishResult{OK: false, Reason: "已达信息托管条目上限"},
	}
	f.app.SetServer(host)

	sh := f.publish(t, share.Visibility{Type: share.VisibilityAll})
	awaitShare(t, "推送被拒", func() bool {
		pubs, _, _ := host.snapshot()
		return len(pubs) == 1
	})
	if _, ok := f.repo.Get(sh.ID); !ok {
		t.Fatal("服务端拒绝托管时本地共享必须保留")
	}
}

// owner 离线时，托管清单要补进「他人共享」列表。
func TestRemoteIncludesHostedShare(t *testing.T) {
	f := newShareFixture(t)
	host := &fakeShareHost{
		connected: true,
		shares: []ports.ServerShareSummary{{
			ShareID: "s-hosted", OwnerID: testPeerHex, Name: "离线共享",
			Visibility: "all", ItemCount: 3, TotalSize: 1024,
		}},
	}
	f.app.SetServer(host)
	f.app.refreshHosted()

	got := f.app.Remote()
	if len(got) != 1 {
		t.Fatalf("托管共享条数 = %d，期望 1", len(got))
	}
	if !got[0].Hosted {
		t.Error("Hosted 应为 true")
	}
	if got[0].Online {
		t.Error("目录里没有该节点，Online 应为 false")
	}
	if got[0].Name != "离线共享" || got[0].FileCount != 3 {
		t.Errorf("元数据不对：%+v", got[0].Summary)
	}
}

// private 一律不展示（服务端本来就只回给 owner，这里做纵深防御）。
func TestRemoteSkipsPrivateHostedShare(t *testing.T) {
	f := newShareFixture(t)
	host := &fakeShareHost{
		connected: true,
		shares: []ports.ServerShareSummary{{
			ShareID: "s-private", OwnerID: testPeerHex, Name: "私有",
			Visibility: "private", ItemCount: 1,
		}},
	}
	f.app.SetServer(host)
	f.app.refreshHosted()

	if got := f.app.Remote(); len(got) != 0 {
		t.Fatalf("私有托管共享不应展示，got %+v", got)
	}
}

// 本地目录里见过摘要时，用摘要里的权威可见性再判一次：
// 挡住「服务端把指定人共享误标成 all」这类越权。
func TestRemoteSecondChecksAgainstDirectorySummary(t *testing.T) {
	f := newShareFixture(t)
	if err := f.peers.Upsert(peer.Peer{
		NodeID:      f.peerID,
		DisplayName: "bob",
		State:       peer.StateOnline,
		LastAddr:    "10.0.0.9:9000",
		Shares: []share.Summary{{
			ShareID: "s-restricted", Name: "指定人共享", OwnerID: testPeerHex,
			Visibility: share.Visibility{Type: share.VisibilityUsers, Allowed: []string{"ffffffffffffffff"}},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	host := &fakeShareHost{
		connected: true,
		shares: []ports.ServerShareSummary{{
			ShareID: "s-restricted", OwnerID: testPeerHex, Name: "指定人共享",
			Visibility: "all", // 服务端被误导/误标
			ItemCount:  1,
		}},
	}
	f.app.SetServer(host)
	f.app.refreshHosted()

	for _, s := range f.app.Remote() {
		if s.ShareID == "s-restricted" {
			t.Fatal("摘要说我不在可见范围，托管条目必须被过滤掉")
		}
	}
}

// 目录与托管都有同一条时只出现一次，且以目录为准（它有权威可见性）。
func TestRemotePrefersDirectoryEntry(t *testing.T) {
	f := newShareFixture(t)
	if err := f.peers.Upsert(peer.Peer{
		NodeID: f.peerID, DisplayName: "bob", State: peer.StateOnline, LastAddr: "10.0.0.9:9000",
		Shares: []share.Summary{{
			ShareID: "s1", Name: "目录里的名字", OwnerID: testPeerHex,
			Visibility: share.Visibility{Type: share.VisibilityAll},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	host := &fakeShareHost{
		connected: true,
		shares: []ports.ServerShareSummary{{
			ShareID: "s1", OwnerID: testPeerHex, Name: "服务端的名字", Visibility: "all", ItemCount: 9,
		}},
	}
	f.app.SetServer(host)
	f.app.refreshHosted()

	got := f.app.Remote()
	if len(got) != 1 {
		t.Fatalf("重复合并：got %d 条", len(got))
	}
	if got[0].Hosted {
		t.Error("目录优先，Hosted 应为 false")
	}
	if got[0].Name != "目录里的名字" {
		t.Errorf("应以目录摘要为准，got %q", got[0].Name)
	}
}

// owner 离线时浏览目录：分页拉全量，页大小与翻页边界都要对。
func TestItemsFallsBackToHostedIndex(t *testing.T) {
	f := newShareFixture(t)
	const total = 1201
	items := make([]ports.ServerShareItem, 0, total)
	for i := 0; i < total; i++ {
		items = append(items, ports.ServerShareItem{
			Path: "f" + itoaTest(i) + ".txt", Name: "f" + itoaTest(i) + ".txt", Size: 1,
		})
	}
	host := &fakeShareHost{
		connected: true,
		shares: []ports.ServerShareSummary{{
			ShareID: "s1", OwnerID: testPeerHex, Name: "大目录", Visibility: "all", ItemCount: total,
		}},
		items: map[string][]ports.ServerShareItem{"s1": items},
	}
	f.app.SetServer(host)
	f.app.refreshHosted()

	got, err := f.app.Items(context.Background(), "s1")
	if err != nil {
		t.Fatalf("Items: %v", err)
	}
	if len(got) != total {
		t.Fatalf("条目数 = %d，期望 %d", len(got), total)
	}
	_, _, starts := host.snapshot()
	want := []int{0, 500, 1000}
	if len(starts) != len(want) {
		t.Fatalf("分页次数 %v，期望 %v", starts, want)
	}
	for i := range want {
		if starts[i] != want[i] {
			t.Fatalf("分页起点 %v，期望 %v", starts, want)
		}
	}
}

// 未接入服务端时，托管路径必须干净地退回原错误（不能让 UI 卡住）。
func TestItemsWithoutServerKeepsOldError(t *testing.T) {
	f := newShareFixture(t)
	if err := f.peers.Upsert(peer.Peer{
		NodeID: f.peerID, DisplayName: "bob", State: peer.StateOffline,
		Shares: []share.Summary{{ShareID: "s1", Name: "离线", OwnerID: testPeerHex,
			Visibility: share.Visibility{Type: share.VisibilityAll}}},
	}); err != nil {
		t.Fatal(err)
	}

	_, err := f.app.Items(context.Background(), "s1")
	if err == nil {
		t.Fatal("owner 离线且无托管时不应返回清单")
	}
}

// 托管状态要能被界面读到：成功为 true，取消后回到 false。
func TestIsHostedReflectsPushResult(t *testing.T) {
	f := newShareFixture(t)
	host := &fakeShareHost{connected: true}
	f.app.SetServer(host)

	sh := f.publish(t, share.Visibility{Type: share.VisibilityAll})
	awaitShare(t, "托管成功", func() bool { return f.app.IsHosted(sh.ID) })

	if err := f.app.Unpublish(sh.ID); err != nil {
		t.Fatalf("Unpublish: %v", err)
	}
	awaitShare(t, "取消后不再托管", func() bool { return !f.app.IsHosted(sh.ID) })
}

// 服务端拒绝时不能把状态标成「已托管」—— 否则用户以为离线可见，实际不可见。
func TestIsHostedFalseWhenRejected(t *testing.T) {
	f := newShareFixture(t)
	host := &fakeShareHost{
		connected: true,
		pubResult: &ports.ServerSharePublishResult{OK: false, Reason: "已达信息托管条目上限"},
	}
	f.app.SetServer(host)

	sh := f.publish(t, share.Visibility{Type: share.VisibilityAll})
	awaitShare(t, "推送被拒", func() bool {
		pubs, _, _ := host.snapshot()
		return len(pubs) == 1
	})
	if f.app.IsHosted(sh.ID) {
		t.Fatal("被拒绝的托管不能标记为成功")
	}
}

func itoaTest(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [12]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
