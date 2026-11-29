package swc

import (
	"fmt"
	"strings"

	"github.com/swarmlink/swarmlink/internal/domain/ports"
)

// 服务端策略与授权（C-07）。
//
// 服务端在 HELLO_ACK / AUTH_ACK / SYNC_RESP 三处都会下发 policy + license：
//   - HELLO_ACK 那份在鉴权前就能拿到，用途是「被拒时告诉用户该怎么改」；
//   - AUTH_ACK 那份最完整（含账号/角色带来的差异）；
//   - SYNC_RESP 每次同步都带，管理员改完策略最迟一个同步节拍内生效。
//
// 线上结构用指针挂在 ack 上：nil 表示服务端没下发（旧版），而不是「全零策略」。
// 这个区分是必须的 —— max_file_size=0 的语义是「不限」，与「没下发」完全相反。

type serverPolicy struct {
	MaxFileSize          int64 `json:"max_file_size"`
	ContentQuotaBytes    int64 `json:"content_quota_bytes"`
	GlobalQuotaBytes     int64 `json:"global_quota_bytes"`
	InfoItemLimit        int   `json:"info_item_limit"`
	MessageRetentionDays int   `json:"message_retention_days"`
	ContentRetentionDays int   `json:"content_retention_days"`
	AuditRetentionDays   int   `json:"audit_retention_days"`
	PresenceIntervalSec  int   `json:"presence_interval_sec"`
	AllowAnonymous       bool  `json:"allow_anonymous"`
	RequireTLS           bool  `json:"require_tls"`
	RelayEnabled         bool  `json:"relay_enabled"`
	RelayMaxFileSize     int64 `json:"relay_max_file_size"`
	RelayKBps            int   `json:"relay_kbps"`
	EncryptAtRest        bool  `json:"encrypt_at_rest"`
	AllowPresenceOnly    bool  `json:"allow_presence_only"`
}

type serverLicense struct {
	Edition       string `json:"edition"`
	LicenseID     string `json:"license_id,omitempty"`
	MaxNodes      int    `json:"max_nodes"`
	MaxConcurrent int    `json:"max_concurrent"`
	IssuedAt      int64  `json:"issued_at,omitempty"`
	ExpiresAt     int64  `json:"expires_at,omitempty"`
	Trial         bool   `json:"trial"`
	Valid         bool   `json:"valid"`
}

func (p *serverPolicy) toPorts() ports.ServerPolicy {
	return ports.ServerPolicy{
		MaxFileSize:          p.MaxFileSize,
		ContentQuotaBytes:    p.ContentQuotaBytes,
		GlobalQuotaBytes:     p.GlobalQuotaBytes,
		InfoItemLimit:        p.InfoItemLimit,
		MessageRetentionDays: p.MessageRetentionDays,
		ContentRetentionDays: p.ContentRetentionDays,
		AuditRetentionDays:   p.AuditRetentionDays,
		PresenceIntervalSec:  p.PresenceIntervalSec,
		AllowAnonymous:       p.AllowAnonymous,
		RequireTLS:           p.RequireTLS,
		RelayEnabled:         p.RelayEnabled,
		RelayMaxFileSize:     p.RelayMaxFileSize,
		RelayKBps:            p.RelayKBps,
		EncryptAtRest:        p.EncryptAtRest,
		AllowPresenceOnly:    p.AllowPresenceOnly,
	}
}

func (l *serverLicense) toPorts() ports.ServerLicense {
	return ports.ServerLicense{
		Edition:       l.Edition,
		LicenseID:     l.LicenseID,
		MaxNodes:      l.MaxNodes,
		MaxConcurrent: l.MaxConcurrent,
		IssuedAt:      l.IssuedAt,
		ExpiresAt:     l.ExpiresAt,
		Trial:         l.Trial,
		Valid:         l.Valid,
	}
}

// reportInfo 把下发的策略/授权交给应用层（组合根接到 ServerApp）。
func (c *Client) reportInfo(p *serverPolicy, l *serverLicense) {
	if c.OnInfo == nil || (p == nil && l == nil) {
		return
	}
	var pol ports.ServerPolicy
	if p != nil {
		pol = p.toPorts()
	}
	var lic ports.ServerLicense
	if l != nil {
		lic = l.toPorts()
	}
	c.OnInfo(pol, lic)
}

// authRejectReason 把「为什么被拒」翻译成用户能照着做的提示。
//
// 只输出「客户端确实违反了某条已知策略」的提示，其余原样返回服务端原因：
// 猜错方向比不给建议更糟（用户会去改一个根本没问题的开关）。
func (c *Client) authRejectReason(reason string, p *serverPolicy, mode string) string {
	hints := make([]string, 0, 2)
	if p != nil {
		if p.RequireTLS && !c.TLS {
			hints = append(hints, "服务端要求 TLS，请在设置中开启「使用 TLS」")
		}
		if !p.AllowAnonymous && mode == "anonymous" {
			hints = append(hints, "服务端不允许匿名接入，请配置令牌（设置页或 SWARMLINK_SERVER_TOKEN）")
		}
	}
	if len(hints) == 0 {
		return reason
	}
	if reason == "" {
		return strings.Join(hints, "；")
	}
	return fmt.Sprintf("%s（%s）", reason, strings.Join(hints, "；"))
}
