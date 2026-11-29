package app

import (
	"log/slog"
	"sync"

	"github.com/swarmlink/swarmlink/internal/domain/ports"
	"github.com/swarmlink/swarmlink/internal/infra/eventbus"
)

// ServerApp 持有服务端下发的策略与授权，以及当前接入状态（C-07 / C-08）。
//
// 为什么单独一个组件而不是塞进 PresenceApp：
//   - PresenceApp 只负责「连上 / 重连」，它不该知道 max_file_size 这类业务约束；
//   - 策略的消费者是 TransferApp / ShareApp / HostingApp 与设置页，
//     它们需要的是一个稳定的查询入口（Policy），而不是一条连接的状态机。
//
// 线程模型：适配器的读循环、PresenceApp 的重连循环、wails 的查询三方并发，
// 因此所有读写都在 mu 下。事件只在【值真的变了】时发布：SYNC_RESP 每 30s
// 重发一次同样的策略，无条件发事件会让设置页每半分钟刷新一次。
type ServerApp struct {
	clk ports.Clock
	bus ports.EventBus
	lg  *slog.Logger

	mu sync.RWMutex
	st ports.ServerStatus

	hookMu   sync.RWMutex
	onPolicy func(ports.ServerPolicy)
}

// NewServerApp 构造服务端状态与策略容器。
func NewServerApp(clk ports.Clock, bus ports.EventBus, lg *slog.Logger) *ServerApp {
	return &ServerApp{
		clk: clk,
		bus: bus,
		lg:  lg,
		st: ports.ServerStatus{
			State:  ports.ServerStateDisabled,
			Detail: "服务端增强未启用",
		},
	}
}

// SetPolicyHook 注册「策略变化」回调（组合根接到 PresenceApp 的心跳间隔等）。
//
// 只在新策略到达或变化时调用；重复的同值下发不会触发。
func (a *ServerApp) SetPolicyHook(fn func(ports.ServerPolicy)) {
	a.hookMu.Lock()
	a.onPolicy = fn
	a.hookMu.Unlock()
}

func (a *ServerApp) policyHook() func(ports.ServerPolicy) {
	a.hookMu.RLock()
	defer a.hookMu.RUnlock()
	return a.onPolicy
}

// OnServerState 实现 ports.ServerStatusSink：报告接入状态变化。
func (a *ServerApp) OnServerState(state, detail string) {
	if state == "" {
		return
	}
	a.mu.Lock()
	changed := a.st.State != state || a.st.Detail != detail
	a.st.State = state
	a.st.Detail = detail
	if changed {
		a.st.UpdatedAt = a.now()
	}
	st := a.st
	a.mu.Unlock()
	if changed {
		a.publish(st)
	}
}

// OnServerEndpoint 实现 ports.ServerStatusSink：报告当前接入的服务端。
func (a *ServerApp) OnServerEndpoint(ep ports.ServerEndpoint) {
	a.mu.Lock()
	changed := a.st.Addr != ep.Addr || a.st.Name != ep.Name ||
		a.st.Fingerprint != ep.Fingerprint || a.st.Edition != ep.Edition
	a.st.Addr = ep.Addr
	a.st.Name = ep.Name
	a.st.Fingerprint = ep.Fingerprint
	a.st.Edition = ep.Edition
	if changed {
		a.st.UpdatedAt = a.now()
	}
	st := a.st
	a.mu.Unlock()
	if changed {
		a.publish(st)
	}
}

// OnServerInfo 实现 ports.ServerStatusSink：接收策略与授权快照。
func (a *ServerApp) OnServerInfo(policy ports.ServerPolicy, license ports.ServerLicense) {
	a.mu.Lock()
	first := !a.st.PolicyKnown
	// Policy 是全字段可比较的结构体（没有 slice/map），直接用 != 判断变化。
	changed := first || a.st.Policy != policy || a.st.License != license
	a.st.PolicyKnown = true
	a.st.Policy = policy
	a.st.License = license
	if changed {
		a.st.UpdatedAt = a.now()
	}
	st := a.st
	a.mu.Unlock()
	if !changed {
		return
	}

	if a.lg != nil {
		// 一条日志把「约束」说清楚：排障时最常问的就是「为什么发不出去」。
		a.lg.Info("服务端策略已更新",
			"max_file_size", policy.MaxFileSize,
			"content_quota", policy.ContentQuotaBytes,
			"info_item_limit", policy.InfoItemLimit,
			"presence_interval_sec", policy.PresenceIntervalSec,
			"license_valid", license.Valid, "edition", license.Edition)
	}
	a.publish(st)
	if fn := a.policyHook(); fn != nil {
		fn(policy)
	}
}

// Policy 返回当前策略；第二个返回值为 false 表示还没拿到过任何策略。
//
// 调用方在 false 时必须按「不受约束」处理：服务端只是增强，
// 没连上时 P2P 传输与共享发布必须照常工作。
func (a *ServerApp) Policy() (ports.ServerPolicy, bool) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.st.Policy, a.st.PolicyKnown
}

// PolicySource 返回可注入给其他应用层的策略查询函数。
func (a *ServerApp) PolicySource() ports.ServerPolicySource {
	return a.Policy
}

// Status 返回当前状态快照（设置页与自检使用）。
func (a *ServerApp) Status() ports.ServerStatus {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.st
}

func (a *ServerApp) now() int64 {
	if a.clk == nil {
		return 0
	}
	return a.clk.Now().UnixMilli()
}

func (a *ServerApp) publish(st ports.ServerStatus) {
	if a.bus == nil {
		return
	}
	a.bus.Publish(eventbus.TopicServerStatus, st)
}
