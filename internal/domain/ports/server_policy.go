package ports

import (
	"context"
	"errors"
)

// ---------------------------------------------------------------------------
// 服务端策略与授权（C-07）
// ---------------------------------------------------------------------------
//
// 服务端在 HELLO_ACK / AUTH_ACK / SYNC_RESP 里下发 policy 与 license，
// 客户端必须【真正执行】而不是只存起来展示：
//   - 策略是管理员对这台机器能做什么的约束（单文件上限、托管配额、条目上限）；
//   - 授权状态决定要不要继续重试（授权过期时反复重连只会把管理页刷满失败记录）。
//
// 与协议的关系：这里只有领域结构，JSON 字段名与帧类型留在 swc 适配器。

// ServerPolicy 是服务端下发的策略快照。
//
// 零值有明确语义：数值 0 表示「不限」（max_file_size / global_quota_bytes），
// 布尔 false 表示「不允许」。因此「服务端没有下发策略」必须用
// PolicyKnown 区分，不能拿零值当默认策略用。
type ServerPolicy struct {
	MaxFileSize          int64 // 单文件上限（字节），0 = 不限
	ContentQuotaBytes    int64 // 每用户内容托管配额，0 = 不限
	GlobalQuotaBytes     int64 // 全局内容托管配额，0 = 不限
	InfoItemLimit        int   // 单用户信息托管条目上限
	MessageRetentionDays int   // 服务端消息保留天数（本地只做提示）
	ContentRetentionDays int
	AuditRetentionDays   int
	PresenceIntervalSec  int  // 心跳与重报节奏（0 = 用本地配置）
	AllowAnonymous       bool // 是否允许匿名接入
	RequireTLS           bool // 是否要求 TLS
	RelayEnabled         bool // 是否开放文件中继（C-06）
	RelayMaxFileSize     int64
	RelayKBps            int
	EncryptAtRest        bool
	AllowPresenceOnly    bool
}

// ServerLicense 是服务端授权状态快照。
type ServerLicense struct {
	Edition       string
	LicenseID     string
	MaxNodes      int
	MaxConcurrent int
	IssuedAt      int64
	ExpiresAt     int64
	Trial         bool
	Valid         bool
}

// 接入状态（与设置页展示一一对应，不要再用自由字符串）。
const (
	// ServerStateDisabled 表示用户关掉了服务端增强。
	ServerStateDisabled = "disabled"
	// ServerStateDiscovering 表示正在探测/等待重连。
	ServerStateDiscovering = "discovering"
	// ServerStateConnected 表示会话已建立。
	ServerStateConnected = "connected"
	// ServerStateRejected 表示服务端明确拒绝（鉴权/授权/策略），重试也没用。
	ServerStateRejected = "rejected"
)

// ServerStatus 是当前接入状态的完整快照（供 UI 与自检消费）。
type ServerStatus struct {
	State  string
	Detail string
	// Addr / Name / Fingerprint 来自发现通告或显式地址。
	Addr        string
	Name        string
	Fingerprint string
	Edition     string
	// PolicyKnown 表示服务端确实下发过策略。
	PolicyKnown bool
	Policy      ServerPolicy
	License     ServerLicense
	// UpdatedAt 是最后一次状态变化（毫秒），用于界面判断「是不是很久没动静」。
	UpdatedAt int64
}

// ServerStatusSink 接收接入状态变化（由 ServerApp 实现，PresenceApp 调用）。
//
// 回调而不是直接依赖 ServerApp：PresenceApp 只该认识 ports，
// 而且测试里换一个记录用的假实现就能断言状态流转。
type ServerStatusSink interface {
	OnServerState(state, detail string)
	OnServerEndpoint(ep ServerEndpoint)
	OnServerInfo(policy ServerPolicy, license ServerLicense)
}

// 服务端明确拒绝的哨兵错误（放在 ports 是为了让 app 层能判断而不 import 适配器）。
var (
	// ErrServerAuthRejected 表示鉴权被拒（令牌/账号/授权到期/并发已满）。
	ErrServerAuthRejected = errors.New("server: 鉴权被拒绝")
	// ErrServerPolicyRejected 表示策略拒绝（仅上报接入被关闭、TLS 要求等）。
	ErrServerPolicyRejected = errors.New("server: 策略拒绝接入")
)

// ServerPolicySource 是可查询当前策略的组件（组合根注入给需要执行策略的应用）。
//
// 返回 (零值, false) 表示还没有拿到策略；此时调用方应按「不受策略约束」处理，
// 而不是按「全部禁止」—— 服务端只是增强，没连上时 P2P 必须照常工作。
type ServerPolicySource func() (ServerPolicy, bool)

// ---------------------------------------------------------------------------
// 内容托管配额（C-07 的 content_quota_bytes 执行面）
// ---------------------------------------------------------------------------

// ContentUsageReader 查询当前身份的托管用量（HostingApp 已实现）。
type ContentUsageReader interface {
	Usage(ctx context.Context) (BlobUsage, error)
}
