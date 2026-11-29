package swc

import (
	"context"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/swarmlink/swarmlink/internal/domain/ports"
)

// 群消息广播（C-05）。
//
// 这条通道与单聊托管共用同一条 TCP 连接，但语义不同：
//   - 单聊是「发给一个人」，失败就进 outbox；
//   - 群是「交给服务端替我扇出」，发送方只发一次，服务端按名册
//     分别推给在线成员、托管给离线成员。
//
// 所以应用层对返回值的用法也不同：GROUP_SEND_ACK 的 delivered/stored
// 只用于日志与诊断，不能当成「全员送达」—— 服务端名册可能落后于本地名册，
// 真正决定出队的仍然是 P2P 的按成员 ACK（见 GroupApp.HandleGroupAck）。

var _ ports.GroupRelay = (*Client)(nil)

// DefaultGroupTimeout 是等待 GROUP_MEMBERS_ACK / GROUP_SEND_ACK 的上限。
//
// 与消息类一致（10s）：这两个请求都是纯数据库写入，服务端不会像
// BLOB_FINISH 那样需要校验整个文件。
const DefaultGroupTimeout = 10 * time.Second

type groupMembersOutcome struct {
	res ports.GroupMembersResult
	err error
}

type groupSendOutcome struct {
	res ports.GroupSendResult
	err error
}

// SetMembers 把群名册同步给服务端（仅群主可调用）。
//
// 应答带 group_id，因此可以并发配对；不用单飞会让「同时改两个群」
// 互相阻塞（改名与拉人是两个独立的用户动作）。
func (c *Client) SetMembers(ctx context.Context, r ports.GroupRoster) (ports.GroupMembersResult, error) {
	if r.GroupID == "" {
		return ports.GroupMembersResult{}, errors.New("swc: 空群 ID")
	}
	conn, err := c.connectedConn()
	if err != nil {
		return ports.GroupMembersResult{}, err
	}
	ch := make(chan groupMembersOutcome, 1)
	c.groupMu.Lock()
	c.membersWait[r.GroupID] = ch
	c.groupMu.Unlock()
	defer func() {
		c.groupMu.Lock()
		delete(c.membersWait, r.GroupID)
		c.groupMu.Unlock()
	}()

	if err := c.write(conn, TypeGroupMembersSet, groupMembersSet{
		GroupID: r.GroupID,
		Name:    r.Name,
		Members: r.Members,
	}); err != nil {
		return ports.GroupMembersResult{}, fmt.Errorf("swc: GROUP_MEMBERS_SET 发送失败: %w", err)
	}

	timer := time.NewTimer(DefaultGroupTimeout)
	defer timer.Stop()
	select {
	case o := <-ch:
		return o.res, o.err
	case <-ctx.Done():
		return ports.GroupMembersResult{}, ctx.Err()
	case <-timer.C:
		return ports.GroupMembersResult{}, errors.New("swc: 等待 GROUP_MEMBERS_ACK 超时")
	}
}

// Subscribe 订阅某个群的实时推送。
//
// 协议没有应答，所以这里只能保证「帧发出去了」。服务端在群名册尚未
// 同步时会回 ERROR（404）而不是静默忽略，那不会断连（见读循环的注释），
// 下一次同步名册后重订阅即可。
func (c *Client) Subscribe(ctx context.Context, groupID string) error {
	return c.groupSubFrame(ctx, TypeGroupSub, groupSub{GroupID: groupID}, groupID)
}

// Unsubscribe 取消订阅（退出 / 解散时调用）。
func (c *Client) Unsubscribe(ctx context.Context, groupID string) error {
	return c.groupSubFrame(ctx, TypeGroupUnsub, groupUnsub{GroupID: groupID}, groupID)
}

func (c *Client) groupSubFrame(ctx context.Context, typ byte, v any, groupID string) error {
	if groupID == "" {
		return errors.New("swc: 空群 ID")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	conn, err := c.connectedConn()
	if err != nil {
		return err
	}
	if err := c.write(conn, typ, v); err != nil {
		return fmt.Errorf("swc: 群订阅帧发送失败: %w", err)
	}
	return nil
}

// subscribeAll 在会话建立后订阅本机所有群。
//
// 放在适配器而不是应用层：重连是适配器才知道的事件，应用层若靠
// 「启动时订阅一次」，断线重连后就再也收不到实时推送（只能等 30s 的
// SYNC 节拍补齐）。Groups 是回调而不是快照，正是为了「订阅时用最新名册」。
func (c *Client) subscribeAll(conn net.Conn) {
	if c.Groups == nil {
		return
	}
	ids := c.Groups()
	for _, id := range ids {
		if id == "" {
			continue
		}
		if err := c.write(conn, TypeGroupSub, groupSub{GroupID: id}); err != nil {
			c.log().Debug("GROUP_SUB 发送失败", "group_id", id, "err", err)
			return
		}
	}
}

// SendGroup 把一条群消息交给服务端扇出。
//
// 与 P2P 那条用同一个 msg_id：接收端按 msg_id 幂等落库，
// 服务端也按 (recipient, msg_id) 幂等，重复提交不会产生重复消息。
func (c *Client) SendGroup(ctx context.Context, m ports.GroupOutbound) (ports.GroupSendResult, error) {
	if m.GroupID == "" || m.MsgID == "" {
		return ports.GroupSendResult{}, errors.New("swc: 群消息缺少 group_id 或 msg_id")
	}
	conn, err := c.connectedConn()
	if err != nil {
		return ports.GroupSendResult{}, err
	}
	ch := make(chan groupSendOutcome, 1)
	c.groupMu.Lock()
	c.sendWait[m.MsgID] = ch
	c.groupMu.Unlock()
	defer func() {
		c.groupMu.Lock()
		delete(c.sendWait, m.MsgID)
		c.groupMu.Unlock()
	}()

	if err := c.write(conn, TypeGroupSend, groupSend{
		GroupID: m.GroupID,
		MsgID:   m.MsgID,
		Content: m.Content,
		MsgType: m.MsgType,
		FileID:  m.FileID,
		SentAt:  m.SentAt,
	}); err != nil {
		return ports.GroupSendResult{}, fmt.Errorf("swc: GROUP_SEND 发送失败: %w", err)
	}

	timer := time.NewTimer(DefaultGroupTimeout)
	defer timer.Stop()
	select {
	case o := <-ch:
		return o.res, o.err
	case <-ctx.Done():
		return ports.GroupSendResult{}, ctx.Err()
	case <-timer.C:
		return ports.GroupSendResult{}, errors.New("swc: 等待 GROUP_SEND_ACK 超时")
	}
}

// ---------------------------------------------------------------------------
// 入站分发
// ---------------------------------------------------------------------------

func (c *Client) dispatchGroupMembersAck(payload []byte) {
	var a groupMembersAck
	if err := decode(payload, &a); err != nil {
		c.log().Warn("GROUP_MEMBERS_ACK 解析失败", "err", err)
		return
	}
	c.groupMu.Lock()
	ch := c.membersWait[a.GroupID]
	c.groupMu.Unlock()
	if ch == nil {
		return
	}
	select {
	case ch <- groupMembersOutcome{res: ports.GroupMembersResult{
		OK: a.OK, Reason: a.Reason, MemberCount: a.MemberCount,
	}}:
	default:
	}
}

func (c *Client) dispatchGroupSendAck(payload []byte) {
	var a groupSendAck
	if err := decode(payload, &a); err != nil {
		c.log().Warn("GROUP_SEND_ACK 解析失败", "err", err)
		return
	}
	c.groupMu.Lock()
	ch := c.sendWait[a.MsgID]
	c.groupMu.Unlock()
	if ch == nil {
		return
	}
	select {
	case ch <- groupSendOutcome{res: ports.GroupSendResult{
		MsgID: a.MsgID, OK: a.OK, Delivered: a.Delivered, Stored: a.Stored, Reason: a.Reason,
	}}:
	default:
	}
}

// handleGroupMsg 把 GROUP_MSG 转成与离线补齐同一种结构。
//
// 不在这里直接调应用层回调：落库可能写盘，而读循环被拖住时心跳 ACK
// 与 BYE 都读不到。与 MSG_DELIVER 一样交给主循环处理。
func (c *Client) handleGroupMsg(payload []byte) (serverMessage, bool) {
	var gm groupMsg
	if err := decode(payload, &gm); err != nil {
		c.log().Warn("GROUP_MSG 解析失败", "err", err)
		return serverMessage{}, false
	}
	if gm.GroupID == "" || gm.MsgID == "" {
		return serverMessage{}, false
	}
	return serverMessage{
		Seq:      gm.Seq,
		MsgID:    gm.MsgID,
		ConvID:   gm.GroupID, // 群会话 ID 就是 group_id，服务端不单独下发
		SenderID: gm.SenderID,
		GroupID:  gm.GroupID,
		Content:  gm.Content,
		MsgType:  gm.MsgType,
		FileID:   gm.FileID,
		SentAt:   gm.SentAt,
	}, true
}
