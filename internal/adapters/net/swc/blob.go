package swc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/swarmlink/swarmlink/internal/domain/ports"
)

// 内容托管（C-03 上传 / C-04 下载）。
//
// 与消息、共享索引的最大区别是【大块二进制】：
//   - 上传：BLOB_CHUNK 是裸字节帧，没有逐块应答，进度只能靠本地记账，
//     真正的校验在 BLOB_FINISH（服务端比对 SHA-256）；
//   - 下载：服务端会连续推 BLOB_DATA，客户端读循环必须只做「投递」，
//     把写盘放到消费端 —— 在读循环里写磁盘等于把心跳、ACK 一起拖住。
//
// 同一连接同时只允许一个下载流：服务端是一问一答式的推流，两个流交错
// 会把 BLOB_DATA 混在一起（帧里没有 share 标识，无法区分归属）。

var _ ports.BlobHost = (*Client)(nil)

// blobChunkSize 是上传播块大小（1 MiB，与服务端 BLOB_DATA 的块大小一致）。
const blobChunkSize = 1 << 20

// blobStreamBuf 是下载流的缓冲帧数：读循环最多领先消费端这么多帧。
//
// 太小会让网络等磁盘，太大则一份下载要吃掉数十 MiB 内存。
const blobStreamBuf = 16

// DefaultBlobTimeout 是等待上传类应答的上限。
//
// 比消息类宽：BLOB_FINISH 需要服务端落盘 + 校验整个文件，10 秒不够。
const DefaultBlobTimeout = 60 * time.Second

type blobInitOutcome struct {
	res ports.BlobInitResult
	err error
}

type blobFinishOutcome struct {
	res ports.BlobFinishResult
	err error
}

type blobReleaseOutcome struct {
	used, quota int64
	err         error
}

// blobEvent 是下载流上的一个事件（HEAD / DATA / END / 错误，四选一）。
type blobEvent struct {
	head *ports.BlobHead
	data []byte
	end  bool
	err  error
}

// Init 申请托管。
func (c *Client) Init(ctx context.Context, req ports.BlobInitRequest) (ports.BlobInitResult, error) {
	if req.Hash == "" || len(req.Hash) != 64 {
		return ports.BlobInitResult{}, errors.New("swc: 内容哈希必须是 64 位 SHA-256")
	}
	conn, err := c.connectedConn()
	if err != nil {
		return ports.BlobInitResult{}, err
	}
	ch := make(chan blobInitOutcome, 1)
	c.blobMu.Lock()
	c.initWait[req.Hash] = ch
	c.blobMu.Unlock()
	defer func() {
		c.blobMu.Lock()
		delete(c.initWait, req.Hash)
		c.blobMu.Unlock()
	}()

	if err := c.write(conn, TypeBlobInit, blobInit{
		Hash: req.Hash, Size: req.Size,
		ShareID: req.ShareID, Path: req.Path, Name: req.Name,
	}); err != nil {
		return ports.BlobInitResult{}, fmt.Errorf("swc: BLOB_INIT 发送失败: %w", err)
	}

	timer := time.NewTimer(DefaultBlobTimeout)
	defer timer.Stop()
	select {
	case o := <-ch:
		return o.res, o.err
	case <-ctx.Done():
		return ports.BlobInitResult{}, ctx.Err()
	case <-timer.C:
		return ports.BlobInitResult{}, errors.New("swc: 等待 BLOB_INIT_ACK 超时")
	}
}

// AppendChunk 追加一块数据。
//
// 没有应答：协议就是这么设计的（逐块 ACK 会让吞吐腰斩）。
// 因此这里只保证「帧发出去了」，内容是否正确由 Finish 说了算。
func (c *Client) AppendChunk(ctx context.Context, data []byte) error {
	if len(data) == 0 {
		return nil
	}
	if len(data) > blobChunkSize {
		return fmt.Errorf("swc: 单块 %d 字节超过上限 %d", len(data), blobChunkSize)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	conn, err := c.connectedConn()
	if err != nil {
		return err
	}
	if err := c.write(conn, TypeBlobChunk, data); err != nil {
		return fmt.Errorf("swc: BLOB_CHUNK 发送失败: %w", err)
	}
	return nil
}

// Finish 提交上传。
func (c *Client) Finish(ctx context.Context, hash, refID string) (ports.BlobFinishResult, error) {
	// FINISH_ACK 不带 hash（服务端结构里没有这个字段），只能串行配对。
	c.finishMu.Lock()
	defer c.finishMu.Unlock()

	conn, err := c.connectedConn()
	if err != nil {
		return ports.BlobFinishResult{}, err
	}
	ch := make(chan blobFinishOutcome, 1)
	c.blobMu.Lock()
	c.finishWait = ch
	c.blobMu.Unlock()
	defer func() {
		c.blobMu.Lock()
		c.finishWait = nil
		c.blobMu.Unlock()
	}()

	if err := c.write(conn, TypeBlobFinish, blobFinish{Hash: hash, RefID: refID}); err != nil {
		return ports.BlobFinishResult{}, fmt.Errorf("swc: BLOB_FINISH 发送失败: %w", err)
	}

	timer := time.NewTimer(DefaultBlobTimeout)
	defer timer.Stop()
	select {
	case o := <-ch:
		return o.res, o.err
	case <-ctx.Done():
		return ports.BlobFinishResult{}, ctx.Err()
	case <-timer.C:
		return ports.BlobFinishResult{}, errors.New("swc: 等待 BLOB_FINISH_ACK 超时")
	}
}

// Release 删除一条托管引用。
func (c *Client) Release(ctx context.Context, refID string) error {
	if refID == "" {
		return nil
	}
	// 应答不带 ref_id：并发释放无法配对，只能串行。
	c.releaseMu.Lock()
	defer c.releaseMu.Unlock()

	conn, err := c.connectedConn()
	if err != nil {
		return err
	}
	ch := make(chan blobReleaseOutcome, 1)
	c.blobMu.Lock()
	c.releaseWait = ch
	c.blobMu.Unlock()
	defer func() {
		c.blobMu.Lock()
		c.releaseWait = nil
		c.blobMu.Unlock()
	}()

	if err := c.write(conn, TypeBlobRelease, blobRelease{RefID: refID}); err != nil {
		return fmt.Errorf("swc: BLOB_RELEASE 发送失败: %w", err)
	}
	timer := time.NewTimer(DefaultBlobTimeout)
	defer timer.Stop()
	select {
	case o := <-ch:
		return o.err
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return errors.New("swc: 等待 BLOB_RELEASE_ACK 超时")
	}
}

// Usage 查询配额用量。
func (c *Client) Usage(ctx context.Context) (ports.BlobUsage, error) {
	c.usageMu.Lock()
	defer c.usageMu.Unlock()

	conn, err := c.connectedConn()
	if err != nil {
		return ports.BlobUsage{}, err
	}
	ch := make(chan ports.BlobUsage, 1)
	c.blobMu.Lock()
	c.usageWait = ch
	c.blobMu.Unlock()
	defer func() {
		c.blobMu.Lock()
		c.usageWait = nil
		c.blobMu.Unlock()
	}()

	if err := c.write(conn, TypeBlobUsageReq, struct{}{}); err != nil {
		return ports.BlobUsage{}, fmt.Errorf("swc: BLOB_USAGE_REQ 发送失败: %w", err)
	}
	timer := time.NewTimer(DefaultBlobTimeout)
	defer timer.Stop()
	select {
	case u := <-ch:
		return u, nil
	case <-ctx.Done():
		return ports.BlobUsage{}, ctx.Err()
	case <-timer.C:
		return ports.BlobUsage{}, errors.New("swc: 等待 BLOB_USAGE_RESP 超时")
	}
}

// Open 按内容哈希打开托管内容。
//
// 只传 hash：非 owner 手里没有 ref_id（它只出现在 owner 的 INIT/FINISH
// 应答里），服务端据此做「按内容定位 + 可见性判定」。
func (c *Client) Open(ctx context.Context, hash string) (ports.BlobReader, error) {
	if hash == "" {
		return nil, errors.New("swc: 空内容哈希")
	}
	conn, err := c.connectedConn()
	if err != nil {
		return nil, err
	}

	// 一次只能有一个下载流（见文件头说明）。
	c.getMu.Lock()
	ch := make(chan blobEvent, blobStreamBuf)
	c.beginGet(ch)
	if err := c.write(conn, TypeBlobGet, blobGet{Hash: hash}); err != nil {
		c.endGet()
		return nil, fmt.Errorf("swc: BLOB_GET 发送失败: %w", err)
	}

	// 首帧必须是 HEAD：拒绝也走 HEAD（OK=false），转成 error 更符合 Go 习惯。
	select {
	case ev := <-ch:
		if ev.err != nil {
			c.endGet()
			return nil, ev.err
		}
		if ev.head == nil {
			c.endGet()
			return nil, errors.New("swc: 下载流首帧不是 BLOB_GET_HEAD")
		}
		return &blobReader{c: c, ch: ch, head: *ev.head}, nil
	case <-ctx.Done():
		c.endGet()
		return nil, ctx.Err()
	case <-time.After(DefaultBlobTimeout):
		c.endGet()
		return nil, errors.New("swc: 等待 BLOB_GET_HEAD 超时")
	}
}

// ---------------------------------------------------------------------------
// 下载流状态（读循环与读取端共享）
// ---------------------------------------------------------------------------

func (c *Client) beginGet(ch chan blobEvent) {
	c.mu.Lock()
	c.activeGet = ch
	c.getOpen = true
	c.mu.Unlock()
}

// endGet 结束当前下载流；重复调用安全（这是整个流程唯一的解锁点）。
func (c *Client) endGet() {
	c.mu.Lock()
	if !c.getOpen {
		c.mu.Unlock()
		return
	}
	c.getOpen = false
	c.activeGet = nil
	c.mu.Unlock()
	c.getMu.Unlock()
}

// deliverGet 把事件交给当前下载流；没有活跃流时丢弃。
func (c *Client) deliverGet(ev blobEvent) {
	c.mu.Lock()
	ch := c.activeGet
	c.mu.Unlock()
	if ch == nil {
		return
	}
	// 投递放在锁外：缓冲满时这里阻塞的是读循环，但绝不能同时卡住 endGet。
	ch <- ev
}

// blobReader 是托管内容的顺序读取器。
type blobReader struct {
	c     *Client
	ch    chan blobEvent
	head  ports.BlobHead
	buf   []byte
	ended bool
}

func (r *blobReader) Head() ports.BlobHead { return r.head }

func (r *blobReader) Read(p []byte) (int, error) {
	for len(r.buf) == 0 {
		if r.ended {
			return 0, io.EOF
		}
		ev := <-r.ch
		if ev.err != nil {
			r.Close()
			return 0, ev.err
		}
		if ev.end {
			r.ended = true
			r.Close()
			return 0, io.EOF
		}
		if ev.head != nil {
			// 重复的 HEAD 不该出现；忽略而不是报错，避免一个脏帧毁掉整次下载。
			continue
		}
		r.buf = ev.data
	}
	n := copy(p, r.buf)
	r.buf = r.buf[n:]
	return n, nil
}

// Close 结束读取。
//
// 未读完就 Close 时不会立刻放开连接：服务端还会继续推完剩余 DATA，
// 必须等 GET_END 到达（由读循环 endGet）才能让下一份下载开始，
// 否则新流会把上一份的残帧当成自己的数据。
func (r *blobReader) Close() error {
	r.ended = true
	r.buf = nil
	// 摘掉接收端但【不】释放 getMu：服务端仍会推完剩余 DATA，
	// 继续投递会塞满缓冲把读循环卡死；立刻解锁又会让新流收下残帧。
	r.c.mu.Lock()
	if r.c.activeGet == r.ch {
		r.c.activeGet = nil
	}
	r.c.mu.Unlock()
	return nil
}

// ---------------------------------------------------------------------------
// 入站分发
// ---------------------------------------------------------------------------

func (c *Client) dispatchBlobInitAck(payload []byte) {
	var a blobInitAck
	if err := decode(payload, &a); err != nil {
		c.log().Warn("BLOB_INIT_ACK 解析失败", "err", err)
		return
	}
	c.blobMu.Lock()
	ch := c.initWait[a.Hash]
	c.blobMu.Unlock()
	if ch == nil {
		return
	}
	select {
	case ch <- blobInitOutcome{res: ports.BlobInitResult{
		Status: a.Status, RefID: a.RefID, Hash: a.Hash, Size: a.Size,
		Uploaded: a.Uploaded, Used: a.Used, Quota: a.Quota, Reason: a.Reason,
	}}:
	default:
	}
}

func (c *Client) dispatchBlobFinishAck(payload []byte) {
	var a blobFinishAck
	if err := decode(payload, &a); err != nil {
		c.log().Warn("BLOB_FINISH_ACK 解析失败", "err", err)
		return
	}
	c.blobMu.Lock()
	ch := c.finishWait
	c.blobMu.Unlock()
	if ch == nil {
		return
	}
	select {
	case ch <- blobFinishOutcome{res: ports.BlobFinishResult{
		OK: a.OK, RefID: a.RefID, Used: a.Used, Quota: a.Quota, Reason: a.Reason,
	}}:
	default:
	}
}

func (c *Client) dispatchBlobReleaseAck(payload []byte) {
	var a blobReleaseAck
	if err := decode(payload, &a); err != nil {
		c.log().Warn("BLOB_RELEASE_ACK 解析失败", "err", err)
		return
	}
	c.blobMu.Lock()
	ch := c.releaseWait
	c.blobMu.Unlock()
	if ch == nil {
		return
	}
	var err error
	if !a.OK {
		err = fmt.Errorf("swc: %s", fallbackText(a.Reason, "服务端拒绝释放"))
	}
	select {
	case ch <- blobReleaseOutcome{used: a.Used, quota: a.Quota, err: err}:
	default:
	}
}

func (c *Client) dispatchBlobUsage(payload []byte) {
	var a blobUsageResp
	if err := decode(payload, &a); err != nil {
		c.log().Warn("BLOB_USAGE_RESP 解析失败", "err", err)
		return
	}
	c.blobMu.Lock()
	ch := c.usageWait
	c.blobMu.Unlock()
	if ch == nil {
		return
	}
	select {
	case ch <- ports.BlobUsage{Used: a.Used, Quota: a.Quota, RefCount: a.RefCount, BlobCount: a.BlobCount}:
	default:
	}
}

func (c *Client) dispatchBlobGetHead(payload []byte) {
	var h blobGetHead
	if err := decode(payload, &h); err != nil {
		c.log().Warn("BLOB_GET_HEAD 解析失败", "err", err)
		return
	}
	if !h.OK {
		c.deliverGet(blobEvent{err: fmt.Errorf("swc: %s", fallbackText(h.Reason, "服务端拒绝下载"))})
		c.endGet()
		return
	}
	c.deliverGet(blobEvent{head: &ports.BlobHead{Hash: h.Hash, Name: h.Name, Size: h.Size}})
}

func (c *Client) dispatchBlobData(payload []byte) {
	c.deliverGet(blobEvent{data: payload})
}

func (c *Client) dispatchBlobGetEnd(payload []byte) {
	c.deliverGet(blobEvent{end: true})
	// 服务端已发完：无论读取端是否还在，都释放下载流，让下一份能开始。
	c.endGet()
}
