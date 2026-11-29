package wails

import (
	"context"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/swarmlink/swarmlink/internal/adapters/config"
	"github.com/swarmlink/swarmlink/internal/domain/ports"
)

// ServerService 暴露「服务端增强」的状态与配额（C-08）。
//
// 为什么单独一个服务而不是塞进 SettingsService：
//   - 设置页打开时就要轮询状态，而 Save 是低频动作，两者节奏完全不同；
//   - 状态是只读快照，混进 Save 的 DTO 会让「保存设置」变成一次状态刷新。
type ServerService struct{ d Deps }

// Status 返回服务端增强的当前状态与策略快照。
//
// 只是读内存：连接/探测都在后台循环里，这个调用不能等网络。
func (s *ServerService) Status() ServerStatusDTO {
	if s.d.Server == nil {
		return ServerStatusDTO{
			State:  ports.ServerStateDisabled,
			Detail: "服务端增强未接入",
		}
	}
	st := s.d.Server.Status()
	return ServerStatusDTO{
		State:       st.State,
		Detail:      st.Detail,
		Addr:        st.Addr,
		Name:        st.Name,
		Fingerprint: st.Fingerprint,
		Edition:     st.Edition,
		PolicyKnown: st.PolicyKnown,

		MaxFileSize:          st.Policy.MaxFileSize,
		ContentQuotaBytes:    st.Policy.ContentQuotaBytes,
		InfoItemLimit:        st.Policy.InfoItemLimit,
		MessageRetentionDays: st.Policy.MessageRetentionDays,
		PresenceIntervalSec:  st.Policy.PresenceIntervalSec,
		RelayEnabled:         st.Policy.RelayEnabled,
		RequireTLS:           st.Policy.RequireTLS,
		AllowAnonymous:       st.Policy.AllowAnonymous,

		LicenseEdition:   st.License.Edition,
		LicenseValid:     st.License.Valid,
		LicenseTrial:     st.License.Trial,
		LicenseExpiresAt: st.License.ExpiresAt,
	}
}

// Usage 查询内容托管的配额用量。
//
// 与 Status 分开：这是一次真实的服务端往返（BLOB_USAGE_REQ），
// 设置页可以异步加载并单独显示失败（没连上时配额本来就是未知的）。
func (s *ServerService) Usage() (QuotaDTO, error) {
	if s.d.Hosting == nil {
		return QuotaDTO{}, errors.New("server: 内容托管未接入")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	u, err := s.d.Hosting.Usage(ctx)
	if err != nil {
		return QuotaDTO{}, err
	}
	return QuotaDTO{
		Used:      u.Used,
		Quota:     u.Quota,
		RefCount:  u.RefCount,
		BlobCount: u.BlobCount,
	}, nil
}

// ---------------------------------------------------------------------------
// 服务端令牌（C-10）
// ---------------------------------------------------------------------------

// SetToken 把服务端令牌保存到系统凭据。
//
// 不进 config.toml：便携模式会随盘带走配置，明文令牌等于把冒充权限也带走。
// 保存后立刻让接入循环重连一次 —— 用户刚填完令牌就期待「连上了」，
// 而不是等下一次退避。
func (s *ServerService) SetToken(token string) error {
	if s.d.Credentials == nil {
		return errors.New("server: 凭据存储未接入")
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return errors.New("server: 令牌不能为空")
	}
	if err := s.d.Credentials.Put(ports.CredentialServerToken, []byte(token)); err != nil {
		return err
	}
	s.reloadPresence()
	return nil
}

// ClearToken 清除已保存的令牌。
func (s *ServerService) ClearToken() error {
	if s.d.Credentials == nil {
		return errors.New("server: 凭据存储未接入")
	}
	if err := s.d.Credentials.Delete(ports.CredentialServerToken); err != nil {
		return err
	}
	s.reloadPresence()
	return nil
}

// TokenState 报告令牌的来源（不泄露内容）。
//
// 为什么要分来源：用户看到的「已配置」必须知道是哪来的 ——
// 系统凭据、环境变量还是配置文件。清除按钮只该清系统凭据里那一份。
func (s *ServerService) TokenState() TokenStateDTO {
	st := TokenStateDTO{}
	if s.d.Credentials != nil {
		st.Stored = s.d.Credentials.Has(ports.CredentialServerToken)
	}
	st.EnvSet = strings.TrimSpace(os.Getenv(config.EnvServerToken)) != ""
	return st
}

// reloadPresence 让接入循环按新凭据重连。
func (s *ServerService) reloadPresence() {
	if s.d.Presence != nil {
		s.d.Presence.Reload()
	}
}
