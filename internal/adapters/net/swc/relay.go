package swc

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"time"

	"github.com/swarmlink/swarmlink/internal/domain/ports"
)

// C-06：文件兜底中继。
//
// 中继解决的是「两端都在线、但互相直连不通」（NAT / 防火墙 / 跨网段被路由挡住）。
// 服务端只做转发：它把发送方的数据原样递给接收方，不落盘、不托管。
//
// 因此中继【不是】离线传输：接收方必须同时在线，而且中继建立后
// 两端之间传的还是同一套文件传输协议（FILE_META / CHUNK / BITMAP …），
// 只是这些帧被包进了 RELAY_DATA 里走服务端转发。
// 这一点很重要：位图、重试、暂停/恢复、落盘校验全部沿用现有实现，
// 不需要为中继再写一套状态机。

var _ ports.RelayPort = (*Client)(nil)

// DefaultRelayTimeout 是等待 RELAY_OPEN_ACK 的上限。
//
// 中继的受理只涉及一次数据库/内存写入，因此和消息类一样取 10s；
// 但它比消息更"重"（后面还要传整个文件），所以给足一点余量。
const DefaultRelayTimeout = 10 * time.Second

// relayOpenOutcome 是 RELAY_OPEN_ACK 的等待结果。
type relayOpenOutcome struct {
	res ports.RelayOpenResult
	err error
}

// OpenRelay 申请一条中继。
//
// 返回 OK 只表示「服务端受理并已通知对方」—— 协议没有对方的回执，
// 对方拒绝（超上限、不想收）时它会发一条 RELAY_CLOSE 过来。
func (c *Client) OpenRelay(ctx context.Context, req ports.RelayOpenRequest) (ports.RelayOpenResult, error) {
	if req.TransferID == "" || req.To == "" {
		return ports.RelayOpenResult{}, errors.New("swc: 中继缺少 transfer_id 或目标")
	}
	conn, err := c.connectedConn()
	if err != nil {
		return ports.RelayOpenResult{}, err
	}
	ch := make(chan relayOpenOutcome, 1)
	c.relayMu.Lock()
	c.relayWait[req.TransferID] = ch
	c.relayMu.Unlock()
	defer func() {
		c.relayMu.Lock()
		delete(c.relayWait, req.TransferID)
		c.relayMu.Unlock()
	}()

	if err := c.write(conn, TypeRelayOpen, relayOpen{
		TransferID: req.TransferID,
		To:         req.To,
		FileName:   req.FileName,
		FileSize:   req.FileSize,
	}); err != nil {
		return ports.RelayOpenResult{}, fmt.Errorf("swc: RELAY_OPEN 发送失败: %w", err)
	}

	timer := time.NewTimer(DefaultRelayTimeout)
	defer timer.Stop()
	select {
	case o := <-ch:
		return o.res, o.err
	case <-ctx.Done():
		return ports.RelayOpenResult{}, ctx.Err()
	case <-timer.C:
		return ports.RelayOpenResult{}, errors.New("swc: 等待 RELAY_OPEN_ACK 超时")
	}
}

// SendRelayData 发送一段中继数据。
//
// 线上载荷是裸字节：[2B idLen][transfer_id][data]。
// 服务端只按 transfer_id 找到对端并原样转发，不解析内容。
func (c *Client) SendRelayData(ctx context.Context, transferID string, data []byte) error {
	if transferID == "" {
		return errors.New("swc: 中继缺少 transfer_id")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	conn, err := c.connectedConn()
	if err != nil {
		return err
	}
	payload, err := encodeRelayData(transferID, data)
	if err != nil {
		return err
	}
	if err := c.write(conn, TypeRelayData, payload); err != nil {
		return fmt.Errorf("swc: RELAY_DATA 发送失败: %w", err)
	}
	return nil
}

// CloseRelay 关闭中继（发送完成后调用，通知服务端摘掉这条转发关系）。
func (c *Client) CloseRelay(ctx context.Context, transferID, reason string) error {
	if transferID == "" {
		return errors.New("swc: 中继缺少 transfer_id")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	conn, err := c.connectedConn()
	if err != nil {
		return err
	}
	if err := c.write(conn, TypeRelayClose, relayClose{TransferID: transferID, Reason: reason}); err != nil {
		return fmt.Errorf("swc: RELAY_CLOSE 发送失败: %w", err)
	}
	return nil
}

// encodeRelayData 组装裸载荷：[2B idLen][transfer_id][data]。
//
// idLen 上限 128：服务端按这个上限校验，超了它会直接丢帧（不回错误），
// 所以本地先挡住，别让一次超长 id 变成"数据发出去但对方永远收不到"。
func encodeRelayData(transferID string, data []byte) ([]byte, error) {
	n := len(transferID)
	if n == 0 || n > 128 {
		return nil, fmt.Errorf("swc: transfer_id 长度非法（%d）", n)
	}
	buf := make([]byte, 0, 2+n+len(data))
	var tmp [2]byte
	binary.BigEndian.PutUint16(tmp[:], uint16(n))
	buf = append(buf, tmp[:]...)
	buf = append(buf, transferID...)
	buf = append(buf, data...)
	return buf, nil
}

// decodeRelayData 解析裸载荷。
func decodeRelayData(payload []byte) (string, []byte, error) {
	if len(payload) < 2 {
		return "", nil, errors.New("swc: RELAY_DATA 太短")
	}
	n := int(binary.BigEndian.Uint16(payload[:2]))
	if n <= 0 || n > 128 || len(payload) < 2+n {
		return "", nil, errors.New("swc: RELAY_DATA 头非法")
	}
	return string(payload[2 : 2+n]), payload[2+n:], nil
}

// ---------------------------------------------------------------------------
// 入站分发
// ---------------------------------------------------------------------------

// dispatchRelayOpenAck 处理中继受理结果。
func (c *Client) dispatchRelayOpenAck(payload []byte) {
	var ack relayOpenAck
	if err := decode(payload, &ack); err != nil {
		c.log().Warn("RELAY_OPEN_ACK 解析失败", "err", err)
		return
	}
	c.relayMu.Lock()
	ch := c.relayWait[ack.TransferID]
	c.relayMu.Unlock()
	if ch == nil {
		return
	}
	select {
	case ch <- relayOpenOutcome{res: ports.RelayOpenResult{OK: ack.OK, Reason: ack.Reason}}:
	default:
	}
}

// handleRelayOpen 处理服务端推来的中继（接收侧入口）。
//
// 服务端转发过来的 RelayOpen.To 是【发送方】的 client_id，
// 所以它就是「谁要给我发文件」。
func (c *Client) handleRelayOpen(payload []byte) {
	var req relayOpen
	if err := decode(payload, &req); err != nil {
		c.log().Warn("RELAY_OPEN 解析失败", "err", err)
		return
	}
	if req.TransferID == "" || c.OnRelay == nil {
		return
	}
	c.OnRelay(ports.RelayEvent{
		Kind:       ports.RelayEventOpen,
		TransferID: req.TransferID,
		From:       req.To,
		FileName:   req.FileName,
		FileSize:   req.FileSize,
	})
}

// handleRelayData 处理中继数据。
func (c *Client) handleRelayData(payload []byte) {
	id, data, err := decodeRelayData(payload)
	if err != nil {
		c.log().Warn("RELAY_DATA 解析失败", "err", err)
		return
	}
	if c.OnRelay == nil {
		return
	}
	c.OnRelay(ports.RelayEvent{
		Kind:       ports.RelayEventData,
		TransferID: id,
		Data:       data,
	})
}

// handleRelayClose 处理中继关闭。
func (c *Client) handleRelayClose(payload []byte) {
	var req relayClose
	if err := decode(payload, &req); err != nil {
		c.log().Warn("RELAY_CLOSE 解析失败", "err", err)
		return
	}
	if c.OnRelay == nil {
		return
	}
	c.OnRelay(ports.RelayEvent{
		Kind:       ports.RelayEventClose,
		TransferID: req.TransferID,
		Reason:     req.Reason,
	})
}
