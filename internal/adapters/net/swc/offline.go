package swc

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"time"

	"github.com/swarmlink/swarmlink/internal/domain/ports"
)

// 离线消息托管（C-01）：把 P2P 不可达的消息交给服务端，并在重连后按游标补齐。
//
// 为什么这套逻辑放在适配器而不是应用层：
//   - 它需要与心跳、上报共用【同一条 TCP 连接】和同一个读循环；
//     SYNC_REQ / MSG_ACK / MSG_DELIVER 必须由持有连接的一方串行处理；
//   - 应用层只提供「收到一条消息该落到哪里」的回调（Handler），
//     不接触帧类型与游标细节（R3：app 不得 import 适配器）。
//
// 写帧必须串行：心跳、上报、MSG_SEND 来自不同 goroutine，
// 交错写会把帧头与载荷拼坏（服务端只能看到流错位然后断连）。

var _ ports.OfflineMessenger = (*Client)(nil)

// ErrNotConnected 表示当前没有可用的服务端会话。
//
// 导出它是因为调用方需要区分「服务端暂时连不上（可以留到 outbox 下次再试）」
// 与「服务端明确拒绝（重试也没用）」，只靠错误字符串无法稳定判别。
var ErrNotConnected = errors.New("swc: 未连接服务端")

// DefaultSendTimeout 是等待 MSG_SEND_ACK 的上限。
const DefaultSendTimeout = 10 * time.Second

// syncInterval 是空闲时的增量同步节拍。
//
// 服务端只在收到 SYNC_REQ 时下发托管消息；实时推送（MSG_DELIVER）覆盖
// 「本机在线时对方发消息」，而「本机不在线期间攒下的」只能靠这个节拍补齐。
// 30s 是体感与开销的折中：离线消息不要求秒级，但也不该等一次重连。
const syncInterval = 30 * time.Second

// syncBatchLimit 是一次同步的条数上限（服务端上限 500，200 是它的默认值）。
const syncBatchLimit = 200

// bind 把连接登记为当前会话，并加载上次的同步游标。
func (c *Client) bind(conn net.Conn) {
	c.mu.Lock()
	c.conn = conn
	c.pending = make(map[string]chan sendOutcome)
	c.mu.Unlock()

	if c.Cursors == nil {
		return
	}
	v, err := c.Cursors.ServerCursor()
	if err != nil {
		c.log().Warn("读取服务端同步游标失败，按 0 处理", "err", err)
		return
	}
	if v > 0 {
		c.mu.Lock()
		if v > c.cursor {
			c.cursor = v
		}
		c.mu.Unlock()
	}
}

// unbind 撤销会话登记，并唤醒所有还在等应答的发送方。
//
// 必须唤醒：断线时那些 goroutine 若继续等满 10s 超时，重连成功后的
// 第一批消息就会被这些「幽灵等待」挡住。
func (c *Client) unbind(conn net.Conn) {
	c.mu.Lock()
	if c.conn != conn {
		c.mu.Unlock()
		return
	}
	c.conn = nil
	pending := c.pending
	c.pending = nil
	c.mu.Unlock()

	for _, ch := range pending {
		select {
		case ch <- sendOutcome{err: ErrNotConnected}:
		default:
		}
	}

	// 共享类请求同样要唤醒：断线后干等 15 秒会让「发布 → 托管」串成
	// 一条数十秒的空转链，而重连后这一次发布本来就会重做。
	c.shareMu.Lock()
	pub := c.publishWait
	idx := c.indexWait
	lw := c.listWait
	rw := c.removeWait
	c.publishWait = make(map[string]chan sharePublishOutcome)
	c.indexWait = make(map[string]chan shareIndexOutcome)
	c.listWait = nil
	c.removeWait = nil
	c.shareMu.Unlock()

	for _, ch := range pub {
		select {
		case ch <- sharePublishOutcome{err: ErrNotConnected}:
		default:
		}
	}
	for _, ch := range idx {
		select {
		case ch <- shareIndexOutcome{err: ErrNotConnected}:
		default:
		}
	}
	if lw != nil {
		select {
		case lw <- shareListOutcome{err: ErrNotConnected}:
		default:
		}
	}
	if rw != nil {
		select {
		case rw <- ErrNotConnected:
		default:
		}
	}

	// 内容托管：断线时把在途的上传/下载全部打断。
	// 下载流尤其不能自己解冻 —— 它持有 getMu，不解会让重连后的第一次
	// 下载永久阻塞在锁上。
	c.blobMu.Lock()
	inits := c.initWait
	fin := c.finishWait
	rel := c.releaseWait
	usg := c.usageWait
	c.initWait = make(map[string]chan blobInitOutcome)
	c.finishWait = nil
	c.releaseWait = nil
	c.usageWait = nil
	c.blobMu.Unlock()

	for _, ch := range inits {
		select {
		case ch <- blobInitOutcome{err: ErrNotConnected}:
		default:
		}
	}
	if fin != nil {
		select {
		case fin <- blobFinishOutcome{err: ErrNotConnected}:
		default:
		}
	}
	if rel != nil {
		select {
		case rel <- blobReleaseOutcome{err: ErrNotConnected}:
		default:
		}
	}
	if usg != nil {
		select {
		case usg <- ports.BlobUsage{}:
		default:
		}
	}
	// 群广播：在途的名册同步与扇出请求同样要打断。
	// 不唤醒的后果与 blob 一样：等待方干等满 10s，而这 10s 里群消息
	// 会被连续重试，服务端看到的是同一批 msg_id 的重复提交。
	c.groupMu.Lock()
	members := c.membersWait
	sends := c.sendWait
	c.membersWait = make(map[string]chan groupMembersOutcome)
	c.sendWait = make(map[string]chan groupSendOutcome)
	c.groupMu.Unlock()

	for _, ch := range members {
		select {
		case ch <- groupMembersOutcome{err: ErrNotConnected}:
		default:
		}
	}
	for _, ch := range sends {
		select {
		case ch <- groupSendOutcome{err: ErrNotConnected}:
		default:
		}
	}

	// 中继受理同样要打断：等满 10s 的代价是发送协程一直占着连接额度。
	c.relayMu.Lock()
	relays := c.relayWait
	c.relayWait = make(map[string]chan relayOpenOutcome)
	c.relayMu.Unlock()
	for _, ch := range relays {
		select {
		case ch <- relayOpenOutcome{err: ErrNotConnected}:
		default:
		}
	}

	// 非阻塞投递：断线时读取端可能已经不再消费，阻塞在这里会拖住 Run 退出。
	c.mu.Lock()
	getCh := c.activeGet
	c.mu.Unlock()
	if getCh != nil {
		select {
		case getCh <- blobEvent{err: ErrNotConnected}:
		default:
		}
	}
	c.endGet()
}

// Connected 报告当前是否有可用会话。
func (c *Client) Connected() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.conn != nil
}

// SendOffline 把一条消息交给服务端托管/转发。
//
// 未连接时立刻返回 ErrNotConnected，绝不在这里等重连：
// 调用方（ChatApp）有自己的 outbox 退避，两处等待会叠加成「一条消息发两次」。
func (c *Client) SendOffline(ctx context.Context, m ports.ServerMessage) (ports.ServerSendResult, error) {
	if m.MsgID == "" {
		return ports.ServerSendResult{}, errors.New("swc: 空消息 ID")
	}
	conn, ch, err := c.register(m.MsgID)
	if err != nil {
		return ports.ServerSendResult{}, err
	}
	defer c.unregister(m.MsgID)

	if err := c.write(conn, TypeMsgSend, msgSend{
		To:      m.RecipientID,
		MsgID:   m.MsgID,
		ConvID:  m.ConvID,
		Content: m.Content,
		MsgType: m.MsgType,
		FileID:  m.FileID,
		SentAt:  m.SentAt,
	}); err != nil {
		return ports.ServerSendResult{}, fmt.Errorf("swc: MSG_SEND 发送失败: %w", err)
	}

	timer := time.NewTimer(DefaultSendTimeout)
	defer timer.Stop()
	select {
	case o := <-ch:
		return o.res, o.err
	case <-ctx.Done():
		return ports.ServerSendResult{}, ctx.Err()
	case <-timer.C:
		return ports.ServerSendResult{}, errors.New("swc: 等待 MSG_SEND_ACK 超时")
	}
}

// sendOutcome 区分「服务端回了应答」与「连接中途断了」。
//
// 不用 Reason 字符串判断断线：那种约定一改文案就会把断线静默当成
// 「服务端拒绝托管」，消息从此再也不会重试。
type sendOutcome struct {
	res ports.ServerSendResult
	err error
}

func (c *Client) register(msgID string) (net.Conn, chan sendOutcome, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn == nil {
		return nil, nil, ErrNotConnected
	}
	ch := make(chan sendOutcome, 1)
	c.pending[msgID] = ch
	return c.conn, ch, nil
}

func (c *Client) unregister(msgID string) {
	c.mu.Lock()
	if c.pending != nil {
		delete(c.pending, msgID)
	}
	c.mu.Unlock()
}

// dispatchSendAck 把 MSG_SEND_ACK 交回等待中的调用方。
func (c *Client) dispatchSendAck(payload []byte) {
	var a msgSendAck
	if err := decode(payload, &a); err != nil {
		c.log().Warn("MSG_SEND_ACK 解析失败", "err", err)
		return
	}
	c.mu.Lock()
	ch := c.pending[a.MsgID]
	if c.pending != nil {
		delete(c.pending, a.MsgID)
	}
	c.mu.Unlock()
	if ch == nil {
		return
	}
	select {
	case ch <- sendOutcome{res: ports.ServerSendResult{
		MsgID:     a.MsgID,
		OK:        a.OK,
		Seq:       a.Seq,
		Stored:    a.Stored,
		Delivered: a.Delivered,
		Reason:    a.Reason,
	}}:
	default:
	}
}

// requestSync 从本地游标开始拉一批托管消息。
func (c *Client) requestSync(conn net.Conn) {
	if err := c.write(conn, TypeSyncReq, syncReq{
		Cursor: c.currentCursor(),
		Limit:  syncBatchLimit,
	}); err != nil {
		c.log().Debug("SYNC_REQ 发送失败", "err", err)
	}
}

func (c *Client) currentCursor() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cursor
}

// advanceCursor 推进并持久化游标（只前进）。
//
// 落库与游标推进的先后顺序是硬要求：先写消息、后推游标。
// 反过来会在「消息写失败但游标已前进」时永久丢消息。
func (c *Client) advanceCursor(v int64) {
	c.mu.Lock()
	if v <= c.cursor {
		c.mu.Unlock()
		return
	}
	c.cursor = v
	c.mu.Unlock()

	if c.Cursors == nil {
		return
	}
	if err := c.Cursors.SetServerCursor(v); err != nil {
		// 游标写失败只影响「重启后是否会重复拉取」：消息本身已幂等落库，
		// 所以这里记一条日志即可，不能因此中断同步。
		c.log().Warn("持久化服务端同步游标失败", "cursor", v, "err", err)
	}
}

// applyDeliver 处理实时推送（MSG_DELIVER）：落库成功才回 MSG_ACK。
func (c *Client) applyDeliver(conn net.Conn, sm serverMessage) {
	if err := c.deliverOne(sm); err != nil {
		// 不 ACK：服务端会在下次 SYNC_REQ 时重新下发同一条，
		// 而落库是 msg_id 幂等的，重放不会产生重复消息。
		c.log().Warn("离线消息落库失败，等待下次同步重试", "msg_id", sm.MsgID, "err", err)
		return
	}
	if err := c.write(conn, TypeMsgAck, msgAck{Cursor: sm.Seq}); err != nil {
		c.log().Debug("MSG_ACK 发送失败", "msg_id", sm.MsgID, "err", err)
	}
}

// applySync 处理一个 SYNC_RESP 批次：逐条落库 → 推进游标 → 回 ACK → 续拉。
func (c *Client) applySync(conn net.Conn, r syncResp) {
	// 策略随每次同步重新下发：管理员改完最迟一个同步节拍生效，不需要重连。
	c.reportInfo(r.Policy, r.License)
	last := c.currentCursor()
	failed := false
	for _, sm := range r.Messages {
		if sm.Seq != 0 && sm.Seq <= last {
			continue // 已处理过（并发请求重叠时会出现）
		}
		if err := c.deliverOne(sm); err != nil {
			c.log().Warn("离线消息落库失败，本轮同步中止", "msg_id", sm.MsgID, "err", err)
			failed = true
			break
		}
		if sm.Seq > last {
			last = sm.Seq
		}
	}
	// 有消息没落库时【不能】采用服务端的 next_cursor：
	// 那会把这一批里失败的那条连同它后面的全部跳过，重启后也补不回来。
	if !failed && r.NextCursor > last {
		last = r.NextCursor
	}
	c.advanceCursor(last)

	if err := c.write(conn, TypeMsgAck, msgAck{Cursor: last}); err != nil {
		c.log().Debug("MSG_ACK 发送失败", "cursor", last, "err", err)
	}
	if r.HasMore && !failed {
		c.requestSync(conn)
	}
}

// deliverOne 把一条线上消息交给应用层落库。
func (c *Client) deliverOne(sm serverMessage) error {
	if c.Handler == nil {
		return nil
	}
	return c.Handler(ports.ServerMessage{
		Seq:         sm.Seq,
		MsgID:       sm.MsgID,
		ConvID:      sm.ConvID,
		SenderID:    sm.SenderID,
		RecipientID: sm.RecipientID,
		GroupID:     sm.GroupID,
		Content:     sm.Content,
		MsgType:     sm.MsgType,
		FileID:      sm.FileID,
		SentAt:      sm.SentAt,
		RecvAt:      sm.CreatedAt,
		Delivered:   sm.Delivered,
	})
}

// log 返回可用的日志器（未注入时退回默认，避免每个调用点判空）。
func (c *Client) log() *slog.Logger {
	if c.Log != nil {
		return c.Log
	}
	return slog.Default()
}

// write 是所有出站帧的唯一出口：串行写保证同一连接上不会出现交错的帧。
func (c *Client) write(conn net.Conn, typ byte, v any) error {
	var payload []byte
	switch b := v.(type) {
	case []byte:
		// 裸字节帧（BLOB_CHUNK）：必须先走这个分支。
		// 交给 JSON 编码会把二进制变成 base64 —— 服务端收到的是字符串，
		// 而它按字节写盘，落下来的文件就比原文件大 1.33 倍且内容错乱。
		payload = b
	case nil:
		payload = nil
	default:
		enc, err := encode(v)
		if err != nil {
			return err
		}
		payload = enc
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	return WriteFrame(conn, typ, payload)
}
