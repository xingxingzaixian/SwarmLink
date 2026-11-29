package wails

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/image/bmp"

	"github.com/swarmlink/swarmlink/internal/adapters/store/mem"
	"github.com/swarmlink/swarmlink/internal/app"
	"github.com/swarmlink/swarmlink/internal/domain/group"
	"github.com/swarmlink/swarmlink/internal/domain/identity"
	"github.com/swarmlink/swarmlink/internal/domain/message"
	"github.com/swarmlink/swarmlink/internal/domain/peer"
	"github.com/swarmlink/swarmlink/internal/domain/ports"
	"github.com/swarmlink/swarmlink/internal/domain/protocol"
	"github.com/swarmlink/swarmlink/internal/domain/transfer"
	"github.com/swarmlink/swarmlink/internal/infra/clock"
	"github.com/swarmlink/swarmlink/internal/infra/eventbus"
)

// 本文件只验证【服务层往下传了什么】，因此全部依赖都用最小 fake：
// 真实网络与落盘不是这里的关注点，把它们拉进来只会让测试变慢变脆。

// NodeID 是 8 字节指纹（16 个 hex 字符），见 identity.nodeIDLen。
const (
	testSelfHex = "1122334455667788"
	testPeerHex = "aabbccddeeff0011"
)

var errNoSession = errors.New("test: 没有可用会话")

// ---------------------------------------------------------------------------
// fake
// ---------------------------------------------------------------------------

type memTransferRepo struct {
	mu   sync.Mutex
	jobs map[string]transfer.Job
}

func newMemTransferRepo() *memTransferRepo {
	return &memTransferRepo{jobs: make(map[string]transfer.Job)}
}

func (r *memTransferRepo) UpsertJob(j transfer.Job) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.jobs[j.JobID] = j
	return nil
}

func (r *memTransferRepo) GetJob(jobID string) (transfer.Job, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	j, ok := r.jobs[jobID]
	if !ok {
		return transfer.Job{}, os.ErrNotExist
	}
	return j, nil
}

func (r *memTransferRepo) get(jobID string) (transfer.Job, bool) {
	j, err := r.GetJob(jobID)
	return j, err == nil
}

func (r *memTransferRepo) FindResumable(identity.NodeID, string, string) (transfer.Job, bool) {
	return transfer.Job{}, false
}

func (r *memTransferRepo) SaveBitmap(string, transfer.ChunkBitmap, int64) error { return nil }

func (r *memTransferRepo) SetJobStatus(jobID string, st transfer.State) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	j, ok := r.jobs[jobID]
	if !ok {
		return os.ErrNotExist
	}
	j.Status = st
	r.jobs[jobID] = j
	return nil
}

func (r *memTransferRepo) ListActive() ([]transfer.Job, error)          { return nil, nil }
func (r *memTransferRepo) ListRecent(limit int) ([]transfer.Job, error) { return nil, nil }

func (r *memTransferRepo) ListWaiting() ([]transfer.Job, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]transfer.Job, 0, len(r.jobs))
	for _, j := range r.jobs {
		// 判据与两个真实实现（mem / sqlite）保持一致：用 AutoStartable()，
		// 而不是自己写一遍「等于 peer_offline」。替身若与实现分叉，
		// 测试会在「排队中的任务能否被拉起」这类问题上给出假绿灯。
		if j.Direction != transfer.DirectionSend ||
			j.Status != transfer.StateIdle ||
			!j.WaitReason.AutoStartable() {
			continue
		}
		out = append(out, j)
	}
	return out, nil
}

// ListByBatch 按批次过滤（与 internal/app 的 stubTransferRepo 同一做法）：
// 整体取消的语义完全依赖「只动这一批」，一个返回全表的替身会让
// 「取消 b1 也把 b2 停了」在测试里照样通过。
func (r *memTransferRepo) ListByBatch(batchID string) ([]transfer.Job, error) {
	if batchID == "" {
		// 空值守卫同样要镜像：替身不镜像实现，测试就会给出假绿灯。
		return nil, fmt.Errorf("%w: fake", ports.ErrEmptyBatchID)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]transfer.Job, 0, len(r.jobs))
	for _, j := range r.jobs {
		if j.BatchID == batchID {
			out = append(out, j)
		}
	}
	return out, nil
}
func (r *memTransferRepo) PurgeFinished(keep int, olderThan time.Time) (int, error) {
	return 0, nil
}

// stubConns 永远没有可用会话：发送会在「任务已建好之后」失败，
// 这正好让我们观察到任务是否用【正确的 job_id】落了库。
type stubConns struct{}

func (stubConns) Dial(context.Context, identity.NodeID, string) (ports.Session, error) {
	return nil, errNoSession
}
func (stubConns) Accept(context.Context) (ports.Session, error)      { return nil, errNoSession }
func (stubConns) SessionOf(identity.NodeID) (ports.Session, bool)    { return nil, false }
func (stubConns) Broadcast(protocol.Frame, ...identity.NodeID) error { return nil }
func (stubConns) Close(identity.NodeID) error                        { return nil }

type emptyDir struct{}

func (emptyDir) Upsert(peer.Peer) error                       { return nil }
func (emptyDir) Get(identity.NodeID) (peer.Peer, bool)        { return peer.Peer{}, false }
func (emptyDir) List(ports.PeerFilter) []peer.Peer            { return nil }
func (emptyDir) MarkOffline(identity.NodeID, time.Time) error { return nil }
func (emptyDir) ResetLiveness() (int, error)                  { return 0, nil }
func (emptyDir) SetSuppressed(identity.NodeID, bool, time.Time) error {
	return nil
}
func (emptyDir) SeenRecently(identity.NodeID, time.Duration) bool { return false }

func selfID(t *testing.T) identity.NodeID {
	t.Helper()
	id, err := identity.ParseNodeID(testSelfHex)
	if err != nil {
		t.Fatalf("解析自身 NodeID: %v", err)
	}
	return id
}

// ---------------------------------------------------------------------------
// SendFolder / CancelBatch / ListBatch
// ---------------------------------------------------------------------------

// capDir 报告指定对端支持目录传输 —— SendFolder 的能力位前提。
type capDir struct {
	peerID identity.NodeID
	caps   peer.Caps
}

func (d capDir) Upsert(peer.Peer) error { return nil }
func (d capDir) Get(id identity.NodeID) (peer.Peer, bool) {
	if id == d.peerID {
		return peer.Peer{NodeID: id, Caps: d.caps}, true
	}
	return peer.Peer{}, false
}
func (d capDir) List(ports.PeerFilter) []peer.Peer            { return nil }
func (d capDir) MarkOffline(identity.NodeID, time.Time) error { return nil }
func (d capDir) ResetLiveness() (int, error)                  { return 0, nil }
func (d capDir) SetSuppressed(identity.NodeID, bool, time.Time) error {
	return nil
}
func (d capDir) SeenRecently(identity.NodeID, time.Duration) bool { return false }

// 与 SendFile 同一条约定：最廉价的校验在返回前同步做。
//
// 路径打错、或把「文件」当成文件夹选中，是最常见的两种失误；让它们当场
// 报错，用户就不必对着一个永远不会出现的批次猜发生了什么。
func TestSendFolderValidatesSynchronously(t *testing.T) {
	repo := newMemTransferRepo()
	peerID, err := identity.ParseNodeID(testPeerHex)
	if err != nil {
		t.Fatalf("解析对端 NodeID: %v", err)
	}
	dir := capDir{peerID: peerID, caps: peer.CapsFolderTransfer}
	tapp := app.NewTransferApp(selfID(t), repo, nil, stubConns{}, dir, nil, clock.New(), nil)
	svc := &TransferService{d: Deps{Transfer: tapp, TransferRepo: repo}}

	root := t.TempDir()
	folder := filepath.Join(root, "照片")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a.jpg", "b.jpg"} {
		if err := os.WriteFile(filepath.Join(folder, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := svc.SendFolder(testPeerHex, filepath.Join(root, "不存在")); err == nil {
		t.Error("路径不存在必须当场报错")
	}
	if _, err := svc.SendFolder(testPeerHex, filepath.Join(folder, "a.jpg")); err == nil {
		t.Error("选中的是文件而不是文件夹时必须当场报错")
	}

	sum, err := svc.SendFolder(testPeerHex, folder)
	if err != nil {
		t.Fatalf("SendFolder: %v", err)
	}
	if sum.BatchID == "" {
		t.Error("batchID 必须由服务层生成（随机且全局唯一），不能由调用方给")
	}
	if sum.FolderName != "照片" || sum.FileCount != 2 {
		t.Errorf("summary = %+v，期望 照片/2 条", sum)
	}

	// 落库的任务必须带上刚才那个 batchID，界面才能靠它聚合
	jobs, err := svc.ListBatch(sum.BatchID)
	if err != nil {
		t.Fatalf("ListBatch: %v", err)
	}
	if len(jobs) != 2 {
		t.Fatalf("ListBatch 返回 %d 条，期望 2", len(jobs))
	}
	for _, j := range jobs {
		if j.BatchID != sum.BatchID || j.RelPath == "" {
			t.Errorf("任务缺少批次信息：%+v", j)
		}
	}
}

// 空 batchID 必须被拒：它会退化成「对本机全部单文件任务下手」。
func TestBatchMethodsRejectEmptyID(t *testing.T) {
	repo := newMemTransferRepo()
	tapp := app.NewTransferApp(selfID(t), repo, nil, stubConns{}, emptyDir{}, nil, clock.New(), nil)
	svc := &TransferService{d: Deps{Transfer: tapp, TransferRepo: repo}}

	if _, err := svc.CancelBatch(""); err == nil {
		t.Error("空 batchID 的取消必须被拒绝")
	}
	if _, err := svc.ListBatch(""); err == nil {
		t.Error("空 batchID 的查询必须被拒绝")
	}
}

// ---------------------------------------------------------------------------
// PeerService.Remove
// ---------------------------------------------------------------------------

// recordingDir 记录 SetSuppressed 调用，并按真实仓储的语义实现 Get / List
// （默认排除 blocked，除非显式 IncludeBlocked）—— 替身不镜像实现，测试就会给出假绿灯。
type recordingDir struct {
	emptyDir
	// blocked 里的 node_id 算「已本地移除」
	blocked map[identity.NodeID]bool
	all     map[identity.NodeID]bool
	calls   []suppressCall
}

type suppressCall struct {
	id         identity.NodeID
	suppressed bool
	at         time.Time
}

func newRecordingDir() *recordingDir {
	return &recordingDir{
		blocked: map[identity.NodeID]bool{},
		all:     map[identity.NodeID]bool{},
	}
}

func (d *recordingDir) Get(id identity.NodeID) (peer.Peer, bool) {
	if !d.all[id] {
		return peer.Peer{}, false
	}
	st := peer.StateDiscovered
	if d.blocked[id] {
		st = peer.StateBlocked
	}
	return peer.Peer{NodeID: id, State: st}, true
}

func (d *recordingDir) List(f ports.PeerFilter) []peer.Peer {
	out := make([]peer.Peer, 0, len(d.all))
	for id := range d.all {
		st := peer.StateDiscovered
		if d.blocked[id] {
			st = peer.StateBlocked
		}
		if f.State != "" {
			if st != f.State {
				continue
			}
		} else if st == peer.StateBlocked && !f.IncludeBlocked {
			continue
		}
		out = append(out, peer.Peer{NodeID: id, State: st})
	}
	return out
}

func (d *recordingDir) SetSuppressed(id identity.NodeID, suppressed bool, at time.Time) error {
	d.calls = append(d.calls, suppressCall{id: id, suppressed: suppressed, at: at})
	// 镜像真实实现：对不存在的行是空操作、绝不插入（见 ports.PeerDirectory 的契约）。
	// 桩不镜像实现，复用它的后续用例就会得到与生产相反的结论。
	if !d.all[id] {
		return nil
	}
	if suppressed {
		d.blocked[id] = true
	} else {
		delete(d.blocked, id)
	}
	return nil
}

// 移除必须真的落到目录上：一次 SetSuppressed(true)，且 node_id 正确。
func TestPeerServiceRemove(t *testing.T) {
	peerID, err := identity.ParseNodeID(testPeerHex)
	if err != nil {
		t.Fatal(err)
	}
	dir := newRecordingDir()
	dir.all[peerID] = true
	svc := &PeerService{d: Deps{PeerDir: dir}}

	if err := svc.Remove(testPeerHex); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if len(dir.calls) != 1 {
		t.Fatalf("SetSuppressed 调用 %d 次，期望 1", len(dir.calls))
	}
	if c := dir.calls[0]; c.id != peerID || !c.suppressed {
		t.Fatalf("调用参数不对：%+v", c)
	} else if c.at.IsZero() {
		// at 必须是调用时刻：零值会把 last_seen 写成 0，破坏 SeenRecently 与列表排序
		t.Fatal("at 不该是零值")
	}
	// 移除后默认列表里就没有它了
	if got := dir.List(ports.PeerFilter{}); len(got) != 0 {
		t.Fatalf("移除后默认列表应不含它，得到 %+v", got)
	}
}

// 非法 nodeID 必须报错而不是静默成功：前端传错时要能看见，且不该产生任何写入。
func TestPeerServiceRemoveRejectsInvalidID(t *testing.T) {
	dir := newRecordingDir()
	svc := &PeerService{d: Deps{PeerDir: dir}}

	if err := svc.Remove("不是 hex"); err == nil {
		t.Fatal("非法 nodeID 必须报错")
	}
	if len(dir.calls) != 0 {
		t.Fatalf("非法输入不该产生目录写入：%+v", dir.calls)
	}
}

// 列表里没有它时是幂等成功（用户的意图已经满足），且不留写入 ——
// 报错只会让 UI 弹一个没有意义的失败。
func TestPeerServiceRemoveIsIdempotentForUnknownPeer(t *testing.T) {
	dir := newRecordingDir()
	svc := &PeerService{d: Deps{PeerDir: dir}}

	if err := svc.Remove(testPeerHex); err != nil {
		t.Fatalf("未知节点应当幂等成功：%v", err)
	}
	if len(dir.calls) != 0 {
		t.Fatalf("未知节点不该产生写入：%+v", dir.calls)
	}
}

// 诊断面板要看到目录的真实规模（含已被移除的条目）：
// 否则「列表 1 条、目录其实 2 条」这种幽灵堆积在诊断里完全看不出来。
func TestDiagnosticsCountsSuppressedPeers(t *testing.T) {
	visible, gone := mkNodeID(t, testSelfHex), mkNodeID(t, testPeerHex)
	dir := newRecordingDir()
	dir.all[visible], dir.all[gone] = true, true
	dir.blocked[gone] = true
	tapp := app.NewTransferApp(selfID(t), newMemTransferRepo(), nil, stubConns{}, emptyDir{}, nil, clock.New(), nil)
	svc := &PeerService{d: Deps{PeerDir: dir, Conns: sessionCounter{}, Transfer: tapp}}

	if got := svc.Diagnostics().PeersTotal; got != 2 {
		t.Fatalf("PeersTotal = %d，期望 2（含被移除条目）", got)
	}
	if got := len(svc.List()); got != 1 {
		t.Fatalf("可见列表 = %d，期望 1（被移除的不显示）", got)
	}
}

// 退出群（本人）：DTO 里自己那条必须立刻变成 active=false，且票号可读。
//
// 这条锁的是「退出权属于本人」在服务层的落地：服务层不能要求调用方是群主，
// 也不能把它做成一次 RPC 到群主 —— 那正是原设计的硬伤。
func TestGroupServiceLeave(t *testing.T) {
	kp, err := identity.GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	clk := clock.NewFake(time.Unix(1_700_000_000, 0))
	owner := mkNodeID(t, testPeerHex)
	self := kp.NodeID()

	groups := mem.NewGroups()
	if err := groups.Upsert(group.Group{
		ID: "g1", Name: "群", OwnerID: owner, Epoch: 1, MintSeq: 2, State: group.StateActive,
		Members: []group.Member{
			{NodeID: owner, Role: group.RoleOwner, AdmitSeq: 1},
			{NodeID: self, Role: group.RoleMember, AdmitSeq: 2},
		},
	}); err != nil {
		t.Fatal(err)
	}
	gapp := app.NewGroupApp(self, kp, groups, mem.NewMessages(clk), mem.NewGroupDeliveries(),
		stubConns{}, mem.NewPeers(clk), eventbus.New(), clk, nil)
	svc := &GroupService{d: Deps{Self: SelfInfo{NodeID: self}, Group: gapp, GroupRepo: groups}}

	dto, err := svc.Leave("g1")
	if err != nil {
		t.Fatalf("Leave: %v", err)
	}
	var me GroupMemberDTO
	for _, m := range dto.Members {
		if m.NodeID == self.String() {
			me = m
		}
	}
	if me.NodeID == "" {
		t.Fatal("退出后自己那条成员记录必须保留（审计与 epoch 一致都要它）")
	}
	if me.Active {
		t.Error("退出后 DTO 里自己必须 active=false，否则前端仍显示在群")
	}
	if me.LeftSeq != me.AdmitSeq || me.LeftSeq == 0 {
		t.Errorf("撕票号 = %d，期望等于票号 %d", me.LeftSeq, me.AdmitSeq)
	}

	// List 与 Leave 返回必须一致：两处各算一遍，UI 就会出现「刚退出又被列成在群」。
	list := svc.List()
	if len(list) != 1 {
		t.Fatalf("List 长度 = %d，期望 1", len(list))
	}
	for _, m := range list[0].Members {
		if m.NodeID == self.String() && m.Active {
			t.Error("List 里的自己仍是 active，与 Leave 的返回值不一致")
		}
	}
}

func mkNodeID(t *testing.T, hex string) identity.NodeID {
	t.Helper()
	id, err := identity.ParseNodeID(hex)
	if err != nil {
		t.Fatalf("解析 %s: %v", hex, err)
	}
	return id
}

// sessionCounter 是 Diagnostics 需要的最小 ConnInspector 替身
// （stubConns 只实现 ports.ConnManager，没有 SessionCount）。
type sessionCounter struct{ n int }

func (c sessionCounter) SessionCount() int { return c.n }

func (sessionCounter) SessionOf(identity.NodeID) (ports.Session, bool) { return nil, false }

// ---------------------------------------------------------------------------
// SendFile 的返回值契约
// ---------------------------------------------------------------------------

// TestSendFileReturnsTheRealJobID 锁住服务层的核心契约：
// 返回的 job_id 必须【就是】任务落库所用的那个 id。
//
// 这是界面能否显示进度的前提 —— 前端拿这个 id 建任务条目，
// 再靠 transfer:progress / done / error 事件里的 job_id 匹配更新。
// 一旦服务层另造一个占位 id，任务条目就永远等不到自己的事件，
// 表现为「文件发出去了但进度条永远不动」。
func TestSendFileReturnsTheRealJobID(t *testing.T) {
	repo := newMemTransferRepo()
	tapp := app.NewTransferApp(selfID(t), repo, nil, stubConns{}, emptyDir{}, nil, clock.New(), nil)
	svc := &TransferService{d: Deps{Transfer: tapp}}

	path := filepath.Join(t.TempDir(), "payload.bin")
	if err := os.WriteFile(path, []byte("swarmlink payload"), 0o644); err != nil {
		t.Fatalf("写测试文件: %v", err)
	}

	jobID, err := svc.SendFile(testPeerHex, path)
	if err != nil {
		t.Fatalf("SendFile: %v", err)
	}
	if jobID == "" {
		t.Fatal("SendFile 必须返回 job_id")
	}

	// 任务在后台 goroutine 里创建，轮询等它出现
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, ok := repo.get(jobID); ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("返回的 job_id %q 从未落库：界面拿到的 id 与真实任务对不上", jobID)
		}
		time.Sleep(10 * time.Millisecond)
	}

	job, _ := repo.get(jobID)
	if job.FileName != "payload.bin" {
		t.Errorf("job.FileName = %q, 期望 payload.bin", job.FileName)
	}
	if got := job.PeerID.String(); got != testPeerHex {
		t.Errorf("job.PeerID = %q, 期望 %q", got, testPeerHex)
	}
	if job.Direction != transfer.DirectionSend {
		t.Errorf("job.Direction = %q, 期望 %q", job.Direction, transfer.DirectionSend)
	}
	if job.FileSize != int64(len("swarmlink payload")) {
		t.Errorf("job.FileSize = %d", job.FileSize)
	}
}

// 取消与立即重试的入参校验：空 job_id 必须在服务层就被挡住，
// 不要下探到 app 层（那里会去查库，错误信息也会更晦涩）。
func TestTransferServiceCancelAndRetryValidateInput(t *testing.T) {
	svc := &TransferService{}
	if err := svc.CancelTransfer(""); err == nil {
		t.Error("空 job_id 必须被拒绝")
	}
	if err := svc.RetryTransfer(""); err == nil {
		t.Error("空 job_id 必须被拒绝")
	}
}

// 等待原因必须透给前端：界面靠它区分「等待对方上线」与「排队中」——
// 两者在 status 上都是 idle/queued，光看状态分不出来。
func TestTransferDTOCarriesWaitReason(t *testing.T) {
	j := transfer.Job{
		JobID: "j1", Status: transfer.StateIdle,
		WaitReason: transfer.WaitPeerOffline, ChunkSize: 1024, FileSize: 2048, TotalChunks: 2,
	}
	if got := ToTransferDTO(j).WaitReason; got != string(transfer.WaitPeerOffline) {
		t.Errorf("waitReason = %q, want %q", got, transfer.WaitPeerOffline)
	}

	// 非等待态不该带这个字段（omitempty 之外也要保证值是空串）
	running := transfer.Job{
		JobID: "j2", Status: transfer.StateTransferring,
		ChunkSize: 1024, FileSize: 2048, TotalChunks: 2,
	}
	if got := ToTransferDTO(running).WaitReason; got != "" {
		t.Errorf("非等待任务的 waitReason = %q，期望空串", got)
	}
}

// ---------------------------------------------------------------------------
// 图片消息：路径/字节两个入口 + 另存为
// ---------------------------------------------------------------------------

func newChatService(t *testing.T) *ChatService {
	t.Helper()
	svc, _ := newChatServiceWithStore(t)
	return svc
}

// newChatServiceWithStore 额外返回仓储：有些断言要证明「除了消息，没写别的」。
func newChatServiceWithStore(t *testing.T) (*ChatService, *mem.Messages) {
	t.Helper()
	clk := clock.New()
	store := mem.NewMessages(clk)
	capp := app.NewChatApp(selfID(t), store, stubConns{}, mem.NewPeers(clk), eventbus.New(), clk, nil)
	return &ChatService{d: Deps{Self: SelfInfo{NodeID: selfID(t)}, Chat: capp}}, store
}

func writeTestPNG(t *testing.T) string {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 32, 24))
	p := filepath.Join(t.TempDir(), "shot.png")
	f, err := os.Create(p)
	if err != nil {
		t.Fatalf("创建文件: %v", err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		t.Fatalf("写 PNG: %v", err)
	}
	return p
}

// 造 GIF / BMP 夹具。
//
// 注意：这两个 import 让本文件对「解码器注册」失去了判别力，
// 因此本测试【不是】注册机制的守卫 —— 真正的守卫是 imagecodec 里
// 「按魔数显式分发 + 显式 import」带来的编译期约束。
// 它的价值在于端到端：用户点「发送」到消息落库这条路上，
// 前端选择器放行的格式确实能走通。
func writeTestGIF(t *testing.T) string {
	t.Helper()
	pal := color.Palette{color.White, color.Black}
	img := image.NewPaletted(image.Rect(0, 0, 24, 16), pal)
	for i := range img.Pix {
		img.Pix[i] = uint8(i % 2)
	}
	p := filepath.Join(t.TempDir(), "anim.gif")
	f, err := os.Create(p)
	if err != nil {
		t.Fatalf("创建文件: %v", err)
	}
	defer f.Close()
	if err := gif.Encode(f, img, nil); err != nil {
		t.Fatalf("写 GIF: %v", err)
	}
	return p
}

func writeTestBMP(t *testing.T) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 24, 16))
	p := filepath.Join(t.TempDir(), "shot.bmp")
	f, err := os.Create(p)
	if err != nil {
		t.Fatalf("创建文件: %v", err)
	}
	defer f.Close()
	if err := bmp.Encode(f, img); err != nil {
		t.Fatalf("写 BMP: %v", err)
	}
	return p
}

// GIF / BMP 在发送链路上必须真的能走通：前端的选择器与拖拽分流都放行了
// 这些后缀，若后端解不开，用户会在点了「发送」之后才收到
// 「不是可识别的图片格式」——而文件明明是一张正常的图片。
func TestSendImageAcceptsGIFAndBMP(t *testing.T) {
	cases := map[string]func(*testing.T) string{
		"gif 保留动图类型": writeTestGIF,
		"bmp 能解码":    writeTestBMP,
	}
	wantMIME := map[string]string{
		"gif 保留动图类型": "image/gif",
		"bmp 能解码":    "image/jpeg", // BMP 没有值得保留的特性，统一转 JPEG
	}

	for name, make := range cases {
		t.Run(name, func(t *testing.T) {
			svc := newChatService(t)
			dto, err := svc.SendImage(testPeerHex, make(t))
			if err != nil {
				t.Fatalf("SendImage: %v", err)
			}
			img, err := message.DecodeInlineImage(dto.Content)
			if err != nil {
				t.Fatalf("解析内联图: %v", err)
			}
			if img.MIME != wantMIME[name] {
				t.Errorf("MIME = %q，期望 %q", img.MIME, wantMIME[name])
			}
		})
	}
}

// 服务层的职责：路径校验 → 读文件 → 压缩 → 编码 → 落库，并回一个图片类型的 DTO。
func TestSendImagePersistsImageDTO(t *testing.T) {
	svc := newChatService(t)

	dto, err := svc.SendImage(testPeerHex, writeTestPNG(t))
	if err != nil {
		t.Fatalf("SendImage: %v", err)
	}
	if dto.MsgType != string(message.MsgTypeImage) {
		t.Errorf("MsgType = %q，期望 image", dto.MsgType)
	}
	if _, err := message.DecodeInlineImage(dto.Content); err != nil {
		t.Fatalf("DTO.content 不是合法的内联图片: %v", err)
	}
}

// 前端上报的「当前会话」必须真的落到决策器的环境快照里。
//
// 这条一旦断了，表现是「用户正看着 A 会话，A 来消息却仍然响铃」——
// 属于最容易被当成「功能没做对」的那种缺陷，因此单独锁一次。
func TestNotifyServiceTracksActiveConversation(t *testing.T) {
	got := ""
	svc := &NotifyService{d: Deps{SetActiveConv: func(id string) { got = id }}}

	if err := svc.SetActiveConversation("conv-1"); err != nil {
		t.Fatal(err)
	}
	if got != "conv-1" {
		t.Fatalf("当前会话 = %q，期望 conv-1", got)
	}

	// 没有开着会话时前端会传空串：不能把它当错误。
	if err := svc.SetActiveConversation(""); err != nil {
		t.Fatal(err)
	}
	if got != "" {
		t.Fatalf("空会话未生效：%q", got)
	}
}

// 组合根没注入回调时不能 panic：NotifyService 是薄壳，
// 缺注入只意味着「提示决策拿不到当前会话」，不该拖垮前端调用。
func TestNotifyServiceWithoutCallbackIsSafe(t *testing.T) {
	svc := &NotifyService{d: Deps{}}
	if err := svc.SetActiveConversation("conv-1"); err != nil {
		t.Fatal(err)
	}
}

// 关闭询问的结论必须原样送到组合根；没有注入时静默成功（超时与点击
// 撞车会多调一次，重复调用不该变成用户眼前的报错）。
func TestNotifyServiceResolveClose(t *testing.T) {
	got := ""
	svc := &NotifyService{d: Deps{ResolveClose: func(action string) error {
		got = action
		return nil
	}}}
	if err := svc.ResolveClose(CloseActionTray); err != nil {
		t.Fatal(err)
	}
	if got != CloseActionTray {
		t.Fatalf("动作 = %q，期望 %q", got, CloseActionTray)
	}

	silent := &NotifyService{d: Deps{}}
	if err := silent.ResolveClose(CloseActionQuit); err != nil {
		t.Fatalf("未注入时应当静默成功：%v", err)
	}
}

// 发图片【绝不能】产生传输任务：传输列表只展示文件传输，
// 图片是消息链路的产物。这条约束一旦破了，用户会在传输列表里
// 看到一堆自己没发过的图片任务，而界面上没有任何东西能解释它们。
//
// mem 仓储同时实现了 ports.ChatStore 与 ports.TransferRepo，
// 因此可以直接断言「传了图，但没有任何 transfer job 落库」。
func TestSendImageCreatesNoTransferJob(t *testing.T) {
	svc, store := newChatServiceWithStore(t)

	if _, err := svc.SendImage(testPeerHex, writeTestPNG(t)); err != nil {
		t.Fatalf("SendImage: %v", err)
	}

	active, err := store.ListActive()
	if err != nil {
		t.Fatalf("ListActive: %v", err)
	}
	recent, err := store.ListRecent(50)
	if err != nil {
		t.Fatalf("ListRecent: %v", err)
	}
	if len(active) != 0 || len(recent) != 0 {
		t.Fatalf("图片消息产生了传输任务：active=%d recent=%d，传输列表会凭空多出条目", len(active), len(recent))
	}
}

// 伪装成图片的文本必须在服务层同步报错，而不是发出去让对方显示一个坏气泡。
func TestSendImageRejectsNonImage(t *testing.T) {
	svc := newChatService(t)
	p := filepath.Join(t.TempDir(), "fake.png")
	if err := os.WriteFile(p, []byte("not an image at all"), 0o644); err != nil {
		t.Fatalf("写文件: %v", err)
	}

	if _, err := svc.SendImage(testPeerHex, p); err == nil {
		t.Fatal("非图片必须报错")
	}
}

// 粘贴路径只有字节没有路径，走 SendImageBytes。
func TestSendImageBytesWorks(t *testing.T) {
	svc := newChatService(t)

	raw, err := os.ReadFile(writeTestPNG(t))
	if err != nil {
		t.Fatalf("读文件: %v", err)
	}
	dto, err := svc.SendImageBytes(testPeerHex, "clipboard.png", base64.StdEncoding.EncodeToString(raw))
	if err != nil {
		t.Fatalf("SendImageBytes: %v", err)
	}
	if dto.MsgType != string(message.MsgTypeImage) {
		t.Errorf("MsgType = %q，期望 image", dto.MsgType)
	}
	if _, err := message.DecodeInlineImage(dto.Content); err != nil {
		t.Fatalf("DTO.content 不是合法的内联图片: %v", err)
	}
}

func TestSendImageBytesRejectsBadPayload(t *testing.T) {
	svc := newChatService(t)
	cases := map[string]string{
		"空数据":       "",
		"非法 base64": "这不是 base64",
		"不是图片":      base64.StdEncoding.EncodeToString([]byte("plain text")),
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := svc.SendImageBytes(testPeerHex, "bad.png", data); err == nil {
				t.Fatal("坏数据必须同步报错")
			}
		})
	}
}

// 另存为：把已入库的图片写回用户选定的路径。
func TestSaveImageWritesDecodedBytes(t *testing.T) {
	svc := newChatService(t)
	sent, err := svc.SendImage(testPeerHex, writeTestPNG(t))
	if err != nil {
		t.Fatalf("SendImage: %v", err)
	}

	dest := filepath.Join(t.TempDir(), "saved.png")
	if err := svc.SaveImage(sent.MsgID, dest); err != nil {
		t.Fatalf("SaveImage: %v", err)
	}
	got, err := os.ReadFile(dest)
	if err != nil {
		t.Fatalf("读取另存文件: %v", err)
	}
	if len(got) == 0 {
		t.Fatal("另存文件为空")
	}
	if _, _, err := image.Decode(bytes.NewReader(got)); err != nil {
		t.Fatalf("另存的文件不是图片: %v", err)
	}
}

// 目标目录不存在时要说清是「位置不对」，而不是让用户对着
// 「保存图片失败: open …: The system cannot find the path specified」猜。
func TestSaveImageRejectsMissingDirectory(t *testing.T) {
	svc := newChatService(t)
	sent, err := svc.SendImage(testPeerHex, writeTestPNG(t))
	if err != nil {
		t.Fatalf("SendImage: %v", err)
	}

	dest := filepath.Join(t.TempDir(), "不存在的目录", "x.png")
	err = svc.SaveImage(sent.MsgID, dest)
	if err == nil {
		t.Fatal("目标目录不存在必须报错")
	}
	if !strings.Contains(err.Error(), "保存位置不存在") {
		t.Errorf("错误信息 = %q，期望点明是保存位置的问题", err.Error())
	}
}

// 对文本消息调用另存为必须是明确错误，而不是写出一堆乱码。
func TestSaveImageRejectsNonImageMessage(t *testing.T) {
	svc := newChatService(t)
	dto, err := svc.SendMessage(testPeerHex, "普通文本")
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	if err := svc.SaveImage(dto.MsgID, filepath.Join(t.TempDir(), "x.jpg")); err == nil {
		t.Fatal("文本消息不得被当作图片保存")
	}
}

// TestSendFileRejectsBadPathSynchronously 保证「路径打错 / 选到目录 / 空文件」
// 这三类失误在 RPC 返回前就报错。
//
// 否则它们会变成一个永远停在「排队中」的任务，用户只能靠猜。
// 注意 Deps 是零值：这些错误都必须在触碰 app 层之前返回，
// 真的走到 app 层会因 nil 解引用崩溃 —— 崩溃本身就是失败信号。
func TestSendFileRejectsBadPathSynchronously(t *testing.T) {
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty.bin")
	if err := os.WriteFile(empty, nil, 0o644); err != nil {
		t.Fatalf("写测试文件: %v", err)
	}

	cases := []struct {
		name string
		peer string
		path string
	}{
		{"文件不存在", testPeerHex, filepath.Join(dir, "nope.bin")},
		{"路径是目录", testPeerHex, dir},
		{"空文件", testPeerHex, empty},
		{"空路径", testPeerHex, ""},
		{"非法 NodeID", "not-a-node-id", empty},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := &TransferService{}
			if _, err := svc.SendFile(tc.peer, tc.path); err == nil {
				t.Fatal("必须同步返回错误，而不是留一个跑不起来的任务")
			}
		})
	}
}
