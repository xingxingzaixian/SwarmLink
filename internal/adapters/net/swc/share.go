package swc

import (
	"context"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/swarmlink/swarmlink/internal/domain/ports"
)

// 共享索引托管（C-02）：把共享的目录元数据托管到服务端。
//
// 三条必须守住的规则：
//  1. 只传元数据，不传文件内容（内容托管是 M3 的 BLOB_* 报文）；
//  2. 发布一律 replace=true —— 服务端的 replace=false 只是按路径覆盖，
//     删掉的文件会永远留在服务端索引里；
//  3. 请求与应答的关联键：publish/index 用 share_id；remove/list 的应答
//     【不带任何关联键】，只能靠单飞（同一时刻只有一个在途）保证不串。

var _ ports.ServerShareHost = (*Client)(nil)

// DefaultShareTimeout 是等待共享类应答的上限。
//
// 比消息类（10s）宽一些：一次发布可能带两万条索引，服务端要写库；
// 而「发布超时」的代价是用户以为托管失败，会反复点。
const DefaultShareTimeout = 15 * time.Second

// sharePageLimit 是拉索引时的单页条数（服务端上限 500）。
const sharePageLimit = 500

type sharePublishOutcome struct {
	res ports.ServerSharePublishResult
	err error
}

type shareIndexOutcome struct {
	page ports.ServerSharePage
	err  error
}

type shareListOutcome struct {
	shares []ports.ServerShareSummary
	err    error
}

// PublishShare 全量替换一条共享的索引。
func (c *Client) PublishShare(ctx context.Context, shareID, name, visibility string, items []ports.ServerShareItem) (ports.ServerSharePublishResult, error) {
	if shareID == "" {
		return ports.ServerSharePublishResult{}, errors.New("swc: 空共享 ID")
	}
	conn, err := c.connectedConn()
	if err != nil {
		return ports.ServerSharePublishResult{}, err
	}

	out := make([]shareItem, 0, len(items))
	for _, it := range items {
		out = append(out, shareItem{
			Path: it.Path, Name: it.Name, Size: it.Size,
			Hash: it.Hash, MTime: it.MTime, IsDir: it.IsDir,
		})
	}

	ch := make(chan sharePublishOutcome, 1)
	c.shareMu.Lock()
	c.publishWait[shareID] = ch
	c.shareMu.Unlock()
	defer func() {
		c.shareMu.Lock()
		delete(c.publishWait, shareID)
		c.shareMu.Unlock()
	}()

	if err := c.write(conn, TypeSharePublish, sharePublish{
		ShareID:    shareID,
		Name:       name,
		Visibility: visibility,
		Replace:    true,
		Items:      out,
	}); err != nil {
		return ports.ServerSharePublishResult{}, fmt.Errorf("swc: SHARE_PUBLISH 发送失败: %w", err)
	}
	return c.waitPublish(ctx, ch)
}

func (c *Client) waitPublish(ctx context.Context, ch chan sharePublishOutcome) (ports.ServerSharePublishResult, error) {
	timer := time.NewTimer(DefaultShareTimeout)
	defer timer.Stop()
	select {
	case o := <-ch:
		return o.res, o.err
	case <-ctx.Done():
		return ports.ServerSharePublishResult{}, ctx.Err()
	case <-timer.C:
		return ports.ServerSharePublishResult{}, errors.New("swc: 等待 SHARE_PUBLISH_ACK 超时")
	}
}

// RemoveShare 取消托管。
func (c *Client) RemoveShare(ctx context.Context, shareID string) error {
	if shareID == "" {
		return nil
	}
	// 应答不带 share_id：并发调用无法区分「哪一条删掉了」，只能串行。
	c.removeMu.Lock()
	defer c.removeMu.Unlock()

	conn, err := c.connectedConn()
	if err != nil {
		return err
	}
	ch := make(chan error, 1)
	c.shareMu.Lock()
	c.removeWait = ch
	c.shareMu.Unlock()
	defer func() {
		c.shareMu.Lock()
		c.removeWait = nil
		c.shareMu.Unlock()
	}()

	if err := c.write(conn, TypeShareRemove, shareRemove{ShareID: shareID}); err != nil {
		return fmt.Errorf("swc: SHARE_REMOVE 发送失败: %w", err)
	}
	timer := time.NewTimer(DefaultShareTimeout)
	defer timer.Stop()
	select {
	case err := <-ch:
		return err
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return errors.New("swc: 等待 SHARE_REMOVE_ACK 超时")
	}
}

// ListShares 拉取托管清单。
func (c *Client) ListShares(ctx context.Context, owner string) ([]ports.ServerShareSummary, error) {
	// 应答不带 owner，同样只能串行。
	c.listMu.Lock()
	defer c.listMu.Unlock()

	conn, err := c.connectedConn()
	if err != nil {
		return nil, err
	}
	ch := make(chan shareListOutcome, 1)
	c.shareMu.Lock()
	c.listWait = ch
	c.shareMu.Unlock()
	defer func() {
		c.shareMu.Lock()
		c.listWait = nil
		c.shareMu.Unlock()
	}()

	if err := c.write(conn, TypeShareListReq, shareListReq{Owner: owner}); err != nil {
		return nil, fmt.Errorf("swc: SHARE_LIST_REQ 发送失败: %w", err)
	}
	timer := time.NewTimer(DefaultShareTimeout)
	defer timer.Stop()
	select {
	case o := <-ch:
		return o.shares, o.err
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
		return nil, errors.New("swc: 等待 SHARE_LIST_RESP 超时")
	}
}

// ShareItems 拉一页托管索引。
func (c *Client) ShareItems(ctx context.Context, shareID string, offset, limit int) (ports.ServerSharePage, error) {
	if shareID == "" {
		return ports.ServerSharePage{}, errors.New("swc: 空共享 ID")
	}
	if limit <= 0 {
		limit = sharePageLimit
	}
	conn, err := c.connectedConn()
	if err != nil {
		return ports.ServerSharePage{}, err
	}
	ch := make(chan shareIndexOutcome, 1)
	c.shareMu.Lock()
	c.indexWait[shareID] = ch
	c.shareMu.Unlock()
	defer func() {
		c.shareMu.Lock()
		delete(c.indexWait, shareID)
		c.shareMu.Unlock()
	}()

	if err := c.write(conn, TypeShareIndexReq, shareIndexReq{
		ShareID: shareID, Offset: offset, Limit: limit,
	}); err != nil {
		return ports.ServerSharePage{}, fmt.Errorf("swc: SHARE_INDEX_REQ 发送失败: %w", err)
	}
	timer := time.NewTimer(DefaultShareTimeout)
	defer timer.Stop()
	select {
	case o := <-ch:
		return o.page, o.err
	case <-ctx.Done():
		return ports.ServerSharePage{}, ctx.Err()
	case <-timer.C:
		return ports.ServerSharePage{}, errors.New("swc: 等待 SHARE_INDEX_RESP 超时")
	}
}

// connectedConn 取当前连接；没有会话时返回 ErrNotConnected。
func (c *Client) connectedConn() (net.Conn, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn == nil {
		return nil, ErrNotConnected
	}
	return c.conn, nil
}

// ---------------------------------------------------------------------------
// 入站分发（由读循环调用，绝不能阻塞）
// ---------------------------------------------------------------------------

func (c *Client) dispatchSharePublish(payload []byte) {
	var a sharePublishAck
	if err := decode(payload, &a); err != nil {
		c.log().Warn("SHARE_PUBLISH_ACK 解析失败", "err", err)
		return
	}
	c.shareMu.Lock()
	ch := c.publishWait[a.ShareID]
	c.shareMu.Unlock()
	if ch == nil {
		return
	}
	select {
	case ch <- sharePublishOutcome{res: ports.ServerSharePublishResult{
		OK:        a.OK,
		Reason:    a.Reason,
		ItemCount: a.ItemCount,
		TotalSize: a.TotalSize,
	}}:
	default:
	}
}

func (c *Client) dispatchShareIndex(payload []byte) {
	var r shareIndexResp
	if err := decode(payload, &r); err != nil {
		c.log().Warn("SHARE_INDEX_RESP 解析失败", "err", err)
		return
	}
	c.shareMu.Lock()
	ch := c.indexWait[r.ShareID]
	c.shareMu.Unlock()
	if ch == nil {
		return
	}
	page := ports.ServerSharePage{
		Share:  toServerShareSummary(r.Share),
		Offset: r.Offset,
		Total:  r.Total,
		Items:  make([]ports.ServerShareItem, 0, len(r.Items)),
	}
	for _, it := range r.Items {
		page.Items = append(page.Items, ports.ServerShareItem{
			Path: it.Path, Name: it.Name, Size: it.Size,
			Hash: it.Hash, MTime: it.MTime, IsDir: it.IsDir,
		})
	}
	if !r.OK {
		select {
		case ch <- shareIndexOutcome{err: fmt.Errorf("swc: %s", fallbackText(r.Reason, "服务端拒绝了索引请求"))}:
		default:
		}
		return
	}
	select {
	case ch <- shareIndexOutcome{page: page}:
	default:
	}
}

func (c *Client) dispatchShareRemove(payload []byte) {
	var a shareRemoveAck
	if err := decode(payload, &a); err != nil {
		c.log().Warn("SHARE_REMOVE_ACK 解析失败", "err", err)
		return
	}
	c.shareMu.Lock()
	ch := c.removeWait
	c.shareMu.Unlock()
	if ch == nil {
		return
	}
	var err error
	if !a.OK {
		err = fmt.Errorf("swc: %s", fallbackText(a.Reason, "服务端拒绝取消托管"))
	}
	select {
	case ch <- err:
	default:
	}
}

func (c *Client) dispatchShareList(payload []byte) {
	var r shareListResp
	if err := decode(payload, &r); err != nil {
		c.log().Warn("SHARE_LIST_RESP 解析失败", "err", err)
		return
	}
	c.shareMu.Lock()
	ch := c.listWait
	c.shareMu.Unlock()
	if ch == nil {
		return
	}
	out := make([]ports.ServerShareSummary, 0, len(r.Shares))
	for _, sh := range r.Shares {
		out = append(out, toServerShareSummary(sh))
	}
	select {
	case ch <- shareListOutcome{shares: out}:
	default:
	}
}

func toServerShareSummary(s serverShare) ports.ServerShareSummary {
	return ports.ServerShareSummary{
		ShareID:     s.ShareID,
		OwnerID:     s.OwnerID,
		Name:        s.Name,
		Visibility:  s.Visibility,
		ItemCount:   s.ItemCount,
		TotalSize:   s.TotalSize,
		UpdatedAt:   s.UpdatedAt,
		OwnerOnline: s.OwnerOnline,
	}
}

func fallbackText(msg, fallback string) string {
	if msg == "" {
		return fallback
	}
	return msg
}
