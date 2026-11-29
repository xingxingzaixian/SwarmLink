package app

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/swarmlink/swarmlink/internal/adapters/store/mem"
	"github.com/swarmlink/swarmlink/internal/domain/group"
	"github.com/swarmlink/swarmlink/internal/domain/identity"
	"github.com/swarmlink/swarmlink/internal/domain/message"
	"github.com/swarmlink/swarmlink/internal/domain/ports"
	"github.com/swarmlink/swarmlink/internal/infra/clock"
	"github.com/swarmlink/swarmlink/internal/infra/eventbus"
)

// C-05 的应用层用例：用假的 GroupRelay 驱动，验的是
// 「群主交名册 / 成员订阅 / 双通道发送 / 服务端群消息落库」四件事。
//
// 不发真实网络请求：服务端只认群主、离线补齐要走游标，这些都无法在
// 单元测试里稳定复现；用假通道可以把「谁被通知、消息有没有出队」看死。

type fakeGroupRelay struct {
	mu      sync.Mutex
	open    bool
	rosters []ports.GroupRoster
	subs    []string
	unsubs  []string
	sent    []ports.GroupOutbound

	setErr  error
	sendErr error
	setRes  ports.GroupMembersResult
	sendRes ports.GroupSendResult
	// setCalls/sendCalls 用于断言「不值得调用时一次都没调」。
	setCalls  int
	sendCalls int
}

func (f *fakeGroupRelay) Connected() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.open
}

func (f *fakeGroupRelay) setOpen(open bool) {
	f.mu.Lock()
	f.open = open
	f.mu.Unlock()
}

func (f *fakeGroupRelay) calls() (set, send int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.setCalls, f.sendCalls
}

func (f *fakeGroupRelay) SetMembers(_ context.Context, r ports.GroupRoster) (ports.GroupMembersResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.setCalls++
	if f.setErr != nil {
		return ports.GroupMembersResult{}, f.setErr
	}
	f.rosters = append(f.rosters, r)
	res := f.setRes
	if !res.OK && res.Reason == "" {
		// 未显式配置时按成功处理：大多数用例关心的是「交了没」，
		// 而不是「服务端怎么回」。
		res.OK = true
	}
	if res.MemberCount == 0 {
		res.MemberCount = len(r.Members)
	}
	return res, nil
}

func (f *fakeGroupRelay) Subscribe(_ context.Context, groupID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.subs = append(f.subs, groupID)
	return nil
}

func (f *fakeGroupRelay) Unsubscribe(_ context.Context, groupID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.unsubs = append(f.unsubs, groupID)
	return nil
}

func (f *fakeGroupRelay) SendGroup(_ context.Context, m ports.GroupOutbound) (ports.GroupSendResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sendCalls++
	if f.sendErr != nil {
		return ports.GroupSendResult{}, f.sendErr
	}
	f.sent = append(f.sent, m)
	res := f.sendRes
	if !res.OK && res.Reason == "" {
		res.OK = true
	}
	if res.MsgID == "" {
		res.MsgID = m.MsgID
	}
	return res, nil
}

func (f *fakeGroupRelay) rosterFor(groupID string) []ports.GroupRoster {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]ports.GroupRoster, 0, 1)
	for _, r := range f.rosters {
		if r.GroupID == groupID {
			out = append(out, r)
		}
	}
	return out
}

func (f *fakeGroupRelay) hasSub(groupID string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, id := range f.subs {
		if id == groupID {
			return true
		}
	}
	return false
}

func (f *fakeGroupRelay) hasUnsub(groupID string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, id := range f.unsubs {
		if id == groupID {
			return true
		}
	}
	return false
}

func (f *fakeGroupRelay) sentFor(msgID string) (ports.GroupOutbound, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, m := range f.sent {
		if m.MsgID == msgID {
			return m, true
		}
	}
	return ports.GroupOutbound{}, false
}

// groupRelayFixture 造一个「本机是群主、带真实密钥对」的 GroupApp。
//
// 需要真实密钥对是因为 commitGroup 会签名：用 nil 的 kp 只能测不签名的路径，
// 而名册同步恰恰挂在签名之后的 commit 上。
type groupRelayFixture struct {
	app    *GroupApp
	relay  *fakeGroupRelay
	store  *mem.Messages
	groups *mem.Groups
	bus    ports.EventBus
	self   identity.NodeID
	kp     *identity.KeyPair
}

func newGroupRelayFixture(t *testing.T) *groupRelayFixture {
	t.Helper()
	kp, err := identity.GenerateKeyPair()
	if err != nil {
		t.Fatalf("生成密钥对: %v", err)
	}
	clk := clock.NewFake(time.Unix(1_700_000_000, 0))
	store := mem.NewMessages(clk)
	groups := mem.NewGroups()
	bus := eventbus.New()
	relay := &fakeGroupRelay{open: true}
	gapp := NewGroupApp(kp.NodeID(), kp, groups, store, mem.NewGroupDeliveries(),
		noConns{}, mem.NewPeers(clk), bus, clk, nil)
	gapp.SetRelay(relay)
	return &groupRelayFixture{
		app: gapp, relay: relay, store: store, groups: groups, bus: bus,
		self: kp.NodeID(), kp: kp,
	}
}

// 群主改一次名册，服务端就要收到一份【只含 active 成员】的快照。
func TestOwnerSyncsRosterToServer(t *testing.T) {
	f := newGroupRelayFixture(t)
	p1 := mustNodeID(t, testPeerHex)

	g, err := f.app.CreateGroup(context.Background(), "跨网段群", []identity.NodeID{p1})
	if err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}
	awaitChat(t, "群主同步名册", func() bool { return len(f.relay.rosterFor(g.ID)) > 0 })

	r := f.relay.rosterFor(g.ID)[0]
	if r.Name != "跨网段群" {
		t.Errorf("群名 = %q", r.Name)
	}
	members := map[string]bool{}
	for _, id := range r.Members {
		members[id] = true
	}
	if !members[f.self.String()] || !members[p1.String()] {
		t.Fatalf("名册应含群主与成员，得到 %v", r.Members)
	}

	// 踢人之后再同步一次：服务端名册里不能还留着他，否则仍然会替他托管消息。
	//
	// 断言「最新一份不含他」而不是「发了两次」：两次变更各自异步上报，
	// 版本控制会让旧那份直接跳过（见 pushRosterToServer）。
	if _, err := f.app.RemoveMember(context.Background(), g.ID, p1); err != nil {
		t.Fatalf("RemoveMember: %v", err)
	}
	awaitChat(t, "移除成员后名册不再包含他", func() bool {
		list := f.relay.rosterFor(g.ID)
		if len(list) == 0 {
			return false
		}
		last := list[len(list)-1]
		for _, id := range last.Members {
			if id == p1.String() {
				return false
			}
		}
		return true
	})
}

// 非群主只能订阅，不能（也不该尝试）上传名册 —— 服务端会直接拒绝，
// 而每次被拒绝都白烧一次往返。
func TestMemberOnlySubscribes(t *testing.T) {
	f := newGroupRelayFixture(t)
	owner := mustNodeID(t, testPeerHex)
	g := group.Group{
		ID: "g-member", Name: "别处的群", OwnerID: owner,
		Epoch: 1, State: group.StateActive,
		Members: []group.Member{
			{NodeID: owner, Role: group.RoleOwner, State: group.MemberActive},
			{NodeID: f.self, Role: group.RoleMember, State: group.MemberActive},
		},
	}
	if err := f.groups.Upsert(g); err != nil {
		t.Fatalf("落库群: %v", err)
	}

	f.app.pushRosterToServer(context.Background(), g)
	awaitChat(t, "成员订阅群", func() bool { return f.relay.hasSub(g.ID) })

	f.relay.mu.Lock()
	calls := f.relay.setCalls
	f.relay.mu.Unlock()
	if calls != 0 {
		t.Fatalf("非群主不该调用 SetMembers，调用了 %d 次", calls)
	}
}

// 一条群消息要同时走 P2P 扇出与服务端扇出，且 msg_id 必须一致；
// 服务端那份成功不能把本地消息标成已送达（新成员可能还没进服务端名册）。
func TestSendGroupMessageAlsoGoesToServer(t *testing.T) {
	fc := clock.NewFake(time.Unix(1_700_000_000, 0))
	gapp, store, _, dir, conns := deliveryFixture(t, fc)
	relay := &fakeGroupRelay{open: true}
	gapp.SetRelay(relay)
	// 只有在线成员才会被 P2P 扇出（离线的人由 outbox 在上线后补投）。
	p1 := mustNodeID(t, testPeerHex)
	if err := dir.Upsert(mkOnlinePeer(p1, fc.Now())); err != nil {
		t.Fatalf("置为在线: %v", err)
	}

	msg, err := gapp.SendGroupMessage(context.Background(), "g1", "跨网段也能收到")
	if err != nil {
		t.Fatalf("SendGroupMessage: %v", err)
	}
	awaitChat(t, "服务端收到同一条群消息", func() bool {
		_, ok := relay.sentFor(msg.MsgID)
		return ok
	})

	out, _ := relay.sentFor(msg.MsgID)
	if out.GroupID != "g1" || out.Content != "跨网段也能收到" || out.MsgType != "text" {
		t.Fatalf("服务端收到的群消息不对：%+v", out)
	}

	got, ok := store.Get(msg.MsgID)
	if !ok {
		t.Fatal("本地消息丢失")
	}
	if got.State != message.StatePending {
		t.Fatalf("服务端扇出成功不该直接出队（仍需按成员的 P2P ACK），state=%s", got.State)
	}
	// P2P 扇出也发生了：在线成员 p1 应该被拨过号。
	awaitChat(t, "P2P 扇出未发生", func() bool { return conns.has(p1) })
}

// 发送时服务端不在线，之后由 outbox 的补投把同一条消息送上去：
// 跨网段成员的 P2P 永远失败，少了这条重试路径他们就永远收不到。
func TestSweepOutboxRetriesOnServer(t *testing.T) {
	fc := clock.NewFake(time.Unix(1_700_000_000, 0))
	gapp, _, _, _, _ := deliveryFixture(t, fc)
	relay := &fakeGroupRelay{open: false}
	gapp.SetRelay(relay)

	msg, err := gapp.SendGroupMessage(context.Background(), "g1", "等连上服务端再发")
	if err != nil {
		t.Fatalf("SendGroupMessage: %v", err)
	}
	// 没连上时一次都不该调用（调用方据此直接回退，不必烧一次超时）。
	time.Sleep(20 * time.Millisecond)
	if _, send := relay.calls(); send != 0 {
		t.Fatalf("未连接时不该调用 SendGroup，调用了 %d 次", send)
	}

	relay.setOpen(true)
	fc.Advance(10 * time.Minute)
	gapp.SweepOutbox(context.Background())

	awaitChat(t, "outbox 补投到服务端", func() bool {
		_, ok := relay.sentFor(msg.MsgID)
		return ok
	})
}

// 服务端下发的群消息：按 group_id 落库、按 msg_id 幂等、只通知 UI 一次。
func TestHandleServerGroupMessageIdempotent(t *testing.T) {
	f := newGroupRelayFixture(t)
	p1 := mustNodeID(t, testPeerHex)

	var mu sync.Mutex
	received := 0
	f.bus.Subscribe(eventbus.TopicChatReceived, func(any) {
		mu.Lock()
		received++
		mu.Unlock()
	})

	sm := ports.ServerMessage{
		Seq: 7, MsgID: "g-msg-1", GroupID: "g-remote", ConvID: "g-remote",
		SenderID: p1.String(), Content: "来自服务端的群消息",
		MsgType: "text", SentAt: f.app.clk.Now().UnixMilli(),
	}
	for i := 0; i < 2; i++ {
		if err := f.app.HandleServerMessage(sm); err != nil {
			t.Fatalf("第 %d 次落库: %v", i+1, err)
		}
	}

	m, ok := f.store.Get("g-msg-1")
	if !ok {
		t.Fatal("群消息未落库")
	}
	if m.ConvID != message.GroupConvID("g-remote") || m.SenderID != p1 {
		t.Errorf("落库结果不对：conv=%q sender=%s", m.ConvID, m.SenderID)
	}
	if m.Direction != message.DirectionIn || m.State != message.StateDelivered {
		t.Errorf("入站群消息应为 in/delivered，got %s/%s", m.Direction, m.State)
	}
	mu.Lock()
	defer mu.Unlock()
	if received != 1 {
		t.Fatalf("重复下发只应通知 UI 一次，got %d", received)
	}
}

// 已知群里，非 active 成员的群消息要丢弃（被踢后服务端名册可能还没更新）。
func TestHandleServerGroupMessageDropsNonMember(t *testing.T) {
	f := newGroupRelayFixture(t)
	p1 := mustNodeID(t, testPeerHex)
	stranger := mustNodeID(t, "0102030405060708")

	g, err := f.app.CreateGroup(context.Background(), "小群", []identity.NodeID{p1})
	if err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}
	if err := f.app.HandleServerMessage(ports.ServerMessage{
		MsgID: "g-bad", GroupID: g.ID, SenderID: stranger.String(), Content: "我不在群里",
	}); err != nil {
		t.Fatalf("丢弃不该报错: %v", err)
	}
	if _, ok := f.store.Get("g-bad"); ok {
		t.Fatal("非成员发来的群消息不该落库")
	}
}

// 退出群之后必须撤销订阅：否则服务端名册更新前会继续推，
// 本地每次都靠成员资格校验丢掉，白耗流量。
func TestLeaveUnsubscribesOnServer(t *testing.T) {
	f := newGroupRelayFixture(t)
	owner := mustNodeID(t, testPeerHex)
	g := group.Group{
		ID: "g-leave", Name: "别人的群", OwnerID: owner,
		Epoch: 1, State: group.StateActive,
		Members: []group.Member{
			{NodeID: owner, Role: group.RoleOwner, AdmitSeq: 1, State: group.MemberActive},
			{NodeID: f.self, Role: group.RoleMember, AdmitSeq: 2, State: group.MemberActive},
		},
	}
	if err := f.groups.Upsert(g); err != nil {
		t.Fatalf("落库群: %v", err)
	}

	if _, err := f.app.Leave(context.Background(), g.ID); err != nil {
		t.Fatalf("Leave: %v", err)
	}
	awaitChat(t, "退出后取消订阅", func() bool { return f.relay.hasUnsub(g.ID) })
}

// 解散群也要撤销订阅（Dissolve 走 commitGroup，不能只广播名册）。
func TestDissolveUnsubscribesOnServer(t *testing.T) {
	f := newGroupRelayFixture(t)
	g, err := f.app.CreateGroup(context.Background(), "要解散的群", nil)
	if err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}
	if _, err := f.app.Dissolve(context.Background(), g.ID); err != nil {
		t.Fatalf("Dissolve: %v", err)
	}
	awaitChat(t, "解散后取消订阅", func() bool { return f.relay.hasUnsub(g.ID) })
}
