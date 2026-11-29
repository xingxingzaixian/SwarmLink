package swc

import (
	"context"

	"github.com/swarmlink/swarmlink/internal/domain/ports"
)

// C-09：向服务端要一份「谁在线」的目录。
//
// 它是发现的补充而不是替代：服务端只知道「上报过的客户端」，
// 而且这份目录是第三方转述（没有签名、没有公钥），所以合并进本地目录时
// 只能标成 discovered —— 真要联系对方仍然走正常握手验签。
//
// 触发时机放在「每次会话建立之后」：与订阅同理，重连后要重新拿一次，
// 否则目录会停在上一次连接时的快照上。

// RequestPeerList 请求服务端返回当前目录。
//
// 没有注册 OnPeers 时直接返回 nil：没人要这份目录，就不该打扰服务端。
func (c *Client) RequestPeerList(ctx context.Context) error {
	if c.OnPeers == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	conn, err := c.connectedConn()
	if err != nil {
		return err
	}
	if err := c.write(conn, TypePeerListReq, peerListReq{}); err != nil {
		return err
	}
	return nil
}

// requestPeerListOnConn 是会话建立后的自动请求（不关心错误：
// 目录只是补充信息，拿不到不影响任何主链路）。
func (c *Client) requestPeerListOnConn() {
	if c.OnPeers == nil {
		return
	}
	if err := c.RequestPeerList(context.Background()); err != nil {
		c.log().Debug("PEER_LIST_REQ 发送失败", "err", err)
	}
}

// dispatchPeerListResp 处理服务端返回的目录。
func (c *Client) dispatchPeerListResp(payload []byte) {
	var resp peerListResp
	if err := decode(payload, &resp); err != nil {
		c.log().Warn("PEER_LIST_RESP 解析失败", "err", err)
		return
	}
	peers := make([]ports.ServerPeer, 0, len(resp.Peers))
	for _, e := range resp.Peers {
		if e.ClientID == "" {
			continue
		}
		peers = append(peers, ports.ServerPeer{
			ClientID: e.ClientID,
			Nickname: e.Nickname,
			Addr:     e.Addr,
			Version:  e.Version,
			Enhanced: e.Enhanced,
			LastSeen: e.LastSeen,
		})
	}
	if c.OnPeers == nil {
		return
	}
	c.OnPeers(peers)
}
