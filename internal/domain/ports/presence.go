package ports

import (
	"context"
	"time"
)

// ---------------------------------------------------------------------------
// 服务端增强版：接入与上报（FR-C-01 / FR-C-02）
// ---------------------------------------------------------------------------
//
// 与 P2P 发现完全解耦：
//   - 上报失败只影响「管理页是否看得见本机」，绝不影响聊天/传输；
//   - 上报内容只有身份与在线状态（§6.2），不含任何消息或文件内容；
//   - 服务端可以是内网任意一台增强版服务端，客户端零配置时靠 UDP 发现。

// ServerEndpoint 是一个已发现或手工配置的增强服务端。
type ServerEndpoint struct {
	// Addr 是 TCP 地址（host:port）。
	Addr string
	// Name 是服务端展示名（发现弹窗要用，§5.5）。
	Name         string
	ServerID     string
	Fingerprint  string
	Edition      string
	RequiresAuth bool
}

// PresenceInfo 是上报给服务端的最小信息。
type PresenceInfo struct {
	ClientID string
	Nickname string
	Version  string
	// OS 形如 windows/amd64，只用于管理页展示。
	OS   string
	Caps []string
}

// PresenceReporter 负责服务端增强版的探测、接入与周期上报。
//
// 实现契约：
//   - Probe 必须在 ctx 或内部超时后尽快返回，不能因为网段里没有服务端而卡住；
//   - Run 建立会话并持续上报，ctx 取消或连接断开时返回；
//   - Run 不得重试：重连与退避由 app 层统一编排（避免两处退避互相打架）。
type PresenceReporter interface {
	Probe(ctx context.Context, discoverAddr string) (ServerEndpoint, error)
	Run(ctx context.Context, ep ServerEndpoint, info PresenceInfo, token string, interval time.Duration) error
}
