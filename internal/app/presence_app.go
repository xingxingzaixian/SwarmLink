package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/swarmlink/swarmlink/internal/domain/identity"
	"github.com/swarmlink/swarmlink/internal/domain/ports"
)

// PresenceApp 编排「服务端增强版」的自动发现、接入与周期上报（FR-C-01/02）。
//
// 它只做三件事：发现 → 连接 → 断线退避重连。
// 上报失败不影响任何 P2P 功能：这是产品底线（§6.1「客户端增强失败不影响基础能力」）。
type PresenceApp struct {
	self identity.NodeID
	rep  ports.PresenceReporter
	clk  ports.Clock
	lg   *slog.Logger

	// Info 返回最新上报信息（昵称是回调，用户改名后无需重连即可生效）。
	Info func() ports.PresenceInfo

	// Sink 接收接入状态变化（C-08）。nil 表示不展示状态（测试与无 UI 场景）。
	Sink ports.ServerStatusSink

	// Token 返回本次连接使用的令牌（C-10）。nil 表示用配置里的值。
	//
	// 做成回调是因为令牌可能存在系统凭据里：用户在设置页改完要立刻生效，
	// 而这里每次连接都会重新求值。
	Token func() string

	// 退避起点/上限，测试可调小；生产用 2s → 60s。
	backoffBase time.Duration
	maxBackoff  time.Duration
	// authBackoff 是「明确被拒」后的等待时间（默认 5 分钟）。
	//
	// 授权到期 / 并发已满 / 策略不允许接入，重连一万次也不会变好，
	// 反而会把管理页刷成一屏失败记录。与网络抖动必须分开。
	authBackoff time.Duration

	mu     sync.Mutex
	cfg    PresenceConfig
	cancel context.CancelFunc
	wake   chan struct{}
	// policyInterval 是服务端策略要求的心跳间隔（0 表示未下发）。
	// 服务端策略优先于本地配置：它是管理员对整网的约束。
	policyInterval time.Duration
}

// PresenceConfig 是上报设置（由组合根从 config 映射）。
type PresenceConfig struct {
	Enabled       bool
	Addr          string
	AutoDiscover  bool
	DiscoverAddrs []string
	Token         string
	Interval      time.Duration
	TLS           bool
}

// NewPresenceApp 构造上报应用。
func NewPresenceApp(self identity.NodeID, rep ports.PresenceReporter, clk ports.Clock, lg *slog.Logger) *PresenceApp {
	return &PresenceApp{
		self:        self,
		rep:         rep,
		clk:         clk,
		lg:          lg,
		backoffBase: 2 * time.Second,
		maxBackoff:  60 * time.Second,
		authBackoff: 5 * time.Minute,
		wake:        make(chan struct{}, 1),
	}
}

// SetPolicy 应用服务端下发的策略（C-07）。
//
// 目前只有心跳间隔需要立刻生效：服务端要求更长的间隔时，继续按本地
// 20s 上报虽然不会被拒（空闲超时 180s），但会白白多打一倍流量；
// 要求更短的间隔时则必须照办，否则会被判空闲断开。
//
// 间隔变化会主动断一次连接：心跳 ticker 在 Run 里是固定的，
// 不重启就永远停在旧间隔。只在值真的变化时重启，避免 SYNC 每 30s
// 重发同一份策略造成反复断连。
func (p *PresenceApp) SetPolicy(pol ports.ServerPolicy) {
	if pol.PresenceIntervalSec <= 0 {
		return
	}
	want := time.Duration(pol.PresenceIntervalSec) * time.Second
	if want < 5*time.Second {
		// 与服务端 Validate 同一下限：过短的心跳对服务端就是一次小型 DoS。
		want = 5 * time.Second
	}
	p.mu.Lock()
	if p.policyInterval == want {
		p.mu.Unlock()
		return
	}
	p.policyInterval = want
	cancel := p.cancel
	p.mu.Unlock()

	if p.lg != nil {
		p.lg.Info("按服务端策略调整心跳间隔", "interval", want)
	}
	if cancel != nil {
		cancel()
	}
}

// effectiveInterval 返回本次连接应使用的心跳间隔。
func (p *PresenceApp) effectiveInterval(local time.Duration) time.Duration {
	p.mu.Lock()
	policy := p.policyInterval
	p.mu.Unlock()
	if policy > 0 {
		return policy
	}
	if local <= 0 {
		return 20 * time.Second
	}
	return local
}

// Apply 更新配置并让当前连接立即按新配置重来。
//
// 立即生效很重要：用户在设置页关掉开关后，不能还继续上报到下次重启
// （与局域网更新的「关掉必须立刻停」是同一类要求）。
func (p *PresenceApp) Apply(cfg PresenceConfig) {
	if cfg.Interval <= 0 {
		cfg.Interval = 20 * time.Second
	}
	p.mu.Lock()
	p.cfg = cfg
	cancel := p.cancel
	p.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// Reload 按当前配置重连一次。
//
// 设置页改了令牌（存进系统凭据）或地址之后调用：用户刚填完就期待
// 「连上了」，而不是等下一次退避（最快 2 秒、最慢 60 秒）。
func (p *PresenceApp) Reload() {
	p.Apply(p.snapshot())
}

// Start 启动后台循环（不阻塞调用方）。
func (p *PresenceApp) Start(ctx context.Context) {
	if p.rep == nil || p.clk == nil {
		return
	}
	go p.loop(ctx)
}

func (p *PresenceApp) snapshot() PresenceConfig {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.cfg
}

func (p *PresenceApp) info() ports.PresenceInfo {
	if p.Info != nil {
		if inf := p.Info(); inf.ClientID != "" {
			return inf
		}
	}
	return ports.PresenceInfo{ClientID: p.self.String()}
}

// token 返回本次连接使用的令牌。
//
// 优先用 Token 回调：令牌可能存在系统凭据里（keystore），
// 用户在设置页改完要【立刻】生效 —— 下一次连接就用新令牌。
// 回调为空或返回空串时退回配置里的值（环境变量那条路）。
func (p *PresenceApp) token(cfg PresenceConfig) string {
	if p.Token != nil {
		if t := strings.TrimSpace(p.Token()); t != "" {
			return t
		}
	}
	return cfg.Token
}

func (p *PresenceApp) loop(ctx context.Context) {
	backoff := p.backoffBase
	for {
		cfg := p.snapshot()
		if !cfg.Enabled {
			p.setState(ports.ServerStateDisabled, "服务端增强已关闭")
			// 关闭时只等「配置变化」或退出，不消耗任何网络动作。
			if !p.wait(ctx, 0) {
				return
			}
			backoff = p.backoffBase
			continue
		}

		p.setState(ports.ServerStateDiscovering, "正在发现服务端增强…")
		ep, err := p.resolve(ctx, cfg)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			// 网段里没有服务端是常态：用 Debug，避免每分钟刷一条 WARN。
			p.lg.Debug("未发现服务端增强版", "err", err)
			p.setState(ports.ServerStateDiscovering, "未发现服务端，稍后重试")
			if !p.wait(ctx, backoff) {
				return
			}
			backoff = p.next(backoff)
			continue
		}

		// 探测期间配置可能已被改掉（例如用户关掉开关）：
		// 这时不能再按旧配置跑一轮，否则「关掉」要等下一次断线才生效。
		if now := p.snapshot(); !sameTarget(cfg, now) {
			continue
		}

		p.lg.Info("已接入服务端增强版", "server", ep.Name, "addr", ep.Addr,
			"edition", ep.Edition, "fingerprint", ep.Fingerprint)
		if p.Sink != nil {
			p.Sink.OnServerEndpoint(ep)
			p.Sink.OnServerState(ports.ServerStateConnected, "已连接")
		}

		runCtx, cancel := context.WithCancel(ctx)
		p.setCancel(cancel)
		start := p.clk.Now()
		runErr := p.rep.Run(runCtx, ep, p.info(), p.token(cfg), p.effectiveInterval(cfg.Interval))
		cancel()

		if ctx.Err() != nil {
			return
		}

		// 鉴权 / 策略拒绝与网络抖动必须分开：
		// 前者重试一万次也不会变好，5 分钟的等待配上明确原因才是有用的反馈；
		// 后者仍走 2s→60s 的快速退避。
		if errors.Is(runErr, ports.ErrServerAuthRejected) ||
			errors.Is(runErr, ports.ErrServerPolicyRejected) {
			p.setState(ports.ServerStateRejected, runErr.Error())
			if p.lg != nil {
				p.lg.Warn("服务端拒绝接入，等待人工处理", "addr", ep.Addr, "err", runErr)
			}
			rejectedBackoff := p.authBackoff
			if rejectedBackoff <= 0 {
				rejectedBackoff = 5 * time.Minute
			}
			// 排掉 Apply 留下的唤醒信号：那是「上一次配置变更」，
			// 而这次连接已经是按最新配置跑的、并且被明确拒绝了。
			// 不排掉的话长退避会被立刻打断一次，变成「2 秒内连撞两次」。
			p.drainWake()
			if !p.wait(ctx, rejectedBackoff) {
				return
			}
			// 不退回 baseBackoff：授权/策略不会自己恢复，快速重连只会刷失败记录。
			backoff = rejectedBackoff
			continue
		}

		// 连续跑够久说明链路健康，重连从最短退避开始，避免「刚断就等一分钟」。
		if p.clk.Now().Sub(start) >= 30*time.Second {
			backoff = p.backoffBase
		}
		if runErr != nil {
			p.lg.Warn("服务端上报中断，将重连", "addr", ep.Addr, "err", runErr)
			p.setState(ports.ServerStateDiscovering, "连接中断，正在重连")
		}
		if !p.wait(ctx, backoff) {
			return
		}
		backoff = p.next(backoff)
	}
}

// drainWake 丢弃一个尚未被消费的「立即重连」信号。
func (p *PresenceApp) drainWake() {
	select {
	case <-p.wake:
	default:
	}
}

// setState 把状态交给展示层（未注入 Sink 时是空操作）。
func (p *PresenceApp) setState(state, detail string) {
	if p.Sink == nil {
		return
	}
	p.Sink.OnServerState(state, detail)
}

// resolve 优先用显式地址；没有地址时才走 UDP 自动发现。
func (p *PresenceApp) resolve(ctx context.Context, cfg PresenceConfig) (ports.ServerEndpoint, error) {
	if cfg.Addr != "" {
		return ports.ServerEndpoint{Addr: cfg.Addr}, nil
	}
	if !cfg.AutoDiscover {
		return ports.ServerEndpoint{}, errors.New("未配置服务端地址，且自动发现已关闭")
	}
	addrs := cfg.DiscoverAddrs
	if len(addrs) == 0 {
		addrs = []string{"127.0.0.1:9555", "255.255.255.255:9555"}
	}
	var lastErr error
	for _, addr := range addrs {
		ep, err := p.rep.Probe(ctx, addr)
		if err == nil {
			return ep, nil
		}
		if ctx.Err() != nil {
			return ports.ServerEndpoint{}, ctx.Err()
		}
		lastErr = err
	}
	return ports.ServerEndpoint{}, fmt.Errorf("探测 %d 个地址均失败: %w", len(addrs), lastErr)
}

func (p *PresenceApp) wait(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		select {
		case <-ctx.Done():
			return false
		case <-p.wake:
			return true
		}
	}
	select {
	case <-ctx.Done():
		return false
	case <-p.wake:
		return true
	case <-p.clk.After(d):
		return true
	}
}

func (p *PresenceApp) next(d time.Duration) time.Duration {
	d *= 2
	if d > p.maxBackoff {
		return p.maxBackoff
	}
	return d
}

func (p *PresenceApp) setCancel(cancel context.CancelFunc) {
	p.mu.Lock()
	p.cancel = cancel
	p.mu.Unlock()
}

// sameTarget 判断两次配置是否指向同一个上报目标。
// 只比较会影响连接决策的字段；DiscoverAddrs 变了也无所谓（下一轮探测才用）。
func sameTarget(a, b PresenceConfig) bool {
	return a.Enabled == b.Enabled &&
		a.Addr == b.Addr &&
		a.AutoDiscover == b.AutoDiscover &&
		a.Token == b.Token &&
		a.Interval == b.Interval &&
		a.TLS == b.TLS
}
