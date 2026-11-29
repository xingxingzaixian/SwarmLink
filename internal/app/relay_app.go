package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/swarmlink/swarmlink/internal/domain/identity"
	"github.com/swarmlink/swarmlink/internal/domain/ports"
	"github.com/swarmlink/swarmlink/internal/domain/protocol"
)

// C-06：文件兜底中继。
//
// 中继本身不承载任何文件语义，它只是把「一串字节」从 A 送到 B。
// 所以客户端要做的是：把现有的文件传输帧（FILE_META / FILE_CHUNK / BITMAP …）
// 包进中继数据发出去，再把收到的中继数据解回帧，交给【同一个】Router 分发 ——
// 位图、重试、暂停/恢复、落盘校验全部沿用现有实现，不需要为中继再写一套状态机。
//
// 中继解决的是「两端都在线、但互相直连不通」（NAT / 防火墙 / 路由挡住）。
// 它不是离线传输：接收方必须同时在线，服务端只做转发、不落盘。

// RelayProvider 是兜底中继的会话提供者。
//
// 抽成接口而不是直接依赖 RelayApp：传输层只关心「能不能给我一条会话」，
// 不该知道会话是怎么来的（直连、种子中继、将来的其它兜底方式）。
type RelayProvider interface {
	// OpenRelaySession 在 P2P 不可达时申请一条中继会话。
	OpenRelaySession(ctx context.Context, peerID identity.NodeID, transferID, fileName string, fileSize int64) (ports.Session, error)
	// Enabled 报告当前是否具备中继条件（策略允许且服务端已连接）。
	Enabled() bool
}

// relayFrameSink 是「解出来的传输帧」的出口。
//
// 生产环境由 *Router 实现（它再分派给 TransferApp 等业务处理器）。
// 抽成接口是为了让这一层可测：断言「帧确实被解出来并交出去了」，
// 而不用把整个传输栈搭起来。
type relayFrameSink interface {
	Handle(sess ports.Session, f protocol.Frame)
}

// RelayApp 管理中继会话的收发两侧。
type RelayApp struct {
	self   identity.NodeID
	port   ports.RelayPort
	router relayFrameSink
	policy ports.ServerPolicySource
	bus    ports.EventBus
	lg     *slog.Logger

	// events 是入站中继事件队列。
	//
	// 为什么要队列：服务端连接的读循环是【全应用的咽喉】——
	// 聊天、群消息、离线补齐都走它。在那里直接处理文件块（要写盘），
	// 一次慢盘就会把心跳都拖掉。因此这里只做非阻塞投递，
	// 真正的处理放到自己的 goroutine 里。
	events chan ports.RelayEvent

	mu       sync.Mutex
	sessions map[string]*relaySession
}

// NewRelayApp 构造中继管理器（不启动消费循环；用 Start 启动）。
func NewRelayApp(
	self identity.NodeID,
	port ports.RelayPort,
	router relayFrameSink,
	policy ports.ServerPolicySource,
	bus ports.EventBus,
	lg *slog.Logger,
) *RelayApp {
	return &RelayApp{
		self:     self,
		port:     port,
		router:   router,
		policy:   policy,
		bus:      bus,
		lg:       lg,
		events:   make(chan ports.RelayEvent, 64),
		sessions: make(map[string]*relaySession),
	}
}

// Start 启动事件消费循环。
func (a *RelayApp) Start(ctx context.Context) {
	if a == nil || a.port == nil {
		return
	}
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case ev := <-a.events:
				a.handle(ev)
			}
		}
	}()
}

// HandleRelay 是适配器侧的中继事件入口。
//
// 必须【非阻塞】：它跑在服务端的读循环里，卡住会连带影响聊天与心跳。
// 队列满时只能丢（并记日志）：中继数据丢了，位图与重试会兜住，
// 而把整条连接拖住的后果要大得多。
func (a *RelayApp) HandleRelay(ev ports.RelayEvent) {
	if a == nil {
		return
	}
	select {
	case a.events <- ev:
	default:
		if a.lg != nil {
			a.lg.Warn("中继事件队列已满，丢弃一条", "kind", ev.Kind, "transfer_id", ev.TransferID)
		}
	}
}

// Enabled 报告当前是否具备中继条件。
func (a *RelayApp) Enabled() bool {
	if a == nil || a.port == nil || !a.port.Connected() {
		return false
	}
	p, ok := a.policySource()
	if !ok {
		return false
	}
	return p.RelayEnabled
}

// policySource 取当前策略（没有策略来源就当没有中继）。
func (a *RelayApp) policySource() (ports.ServerPolicy, bool) {
	if a.policy == nil {
		return ports.ServerPolicy{}, false
	}
	return a.policy()
}

// OpenRelaySession 申请一条中继会话（发送侧）。
//
// 三道闸门，缺一不可：
//  1. 策略允许（relay_enabled）；服务端没开中继时它会逐个拒绝，
//     但我们先自己判断，省掉一次无谓的往返；
//  2. 文件大小不超过 relay_max_file_size（中继直接吃服务器带宽）；
//  3. 服务端已连接。
func (a *RelayApp) OpenRelaySession(
	ctx context.Context,
	peerID identity.NodeID,
	transferID, fileName string,
	fileSize int64,
) (ports.Session, error) {
	if a == nil || a.port == nil {
		return nil, errors.New("relay: 未接入服务端")
	}
	p, ok := a.policySource()
	if !ok || !p.RelayEnabled {
		return nil, errors.New("relay: 服务端未开放兜底转发")
	}
	if p.RelayMaxFileSize > 0 && fileSize > p.RelayMaxFileSize {
		return nil, fmt.Errorf("relay: 文件超过中继上限（%s）", formatBytes(p.RelayMaxFileSize))
	}
	if !a.port.Connected() {
		return nil, errors.New("relay: 服务端未连接")
	}

	res, err := a.port.OpenRelay(ctx, ports.RelayOpenRequest{
		TransferID: transferID,
		To:         peerID.String(),
		FileName:   fileName,
		FileSize:   fileSize,
	})
	if err != nil {
		return nil, err
	}
	if !res.OK {
		reason := res.Reason
		if reason == "" {
			reason = "服务端拒绝"
		}
		return nil, fmt.Errorf("relay: %s", reason)
	}

	sess := newRelaySession(peerID, transferID, a.port)
	a.putSession(sess)
	go a.pump(sess)
	if a.lg != nil {
		a.lg.Info("已改用服务端兜底中继", "peer_id", peerID.String(), "transfer_id", transferID)
	}
	return sess, nil
}

// handle 分发一条中继事件。
func (a *RelayApp) handle(ev ports.RelayEvent) {
	switch ev.Kind {
	case ports.RelayEventOpen:
		a.accept(ev)
	case ports.RelayEventData:
		a.feed(ev)
	case ports.RelayEventClose:
		a.drop(ev)
	}
}

// accept 建立入站中继会话（接收侧）。
func (a *RelayApp) accept(ev ports.RelayEvent) {
	from, err := identity.ParseNodeID(ev.From)
	if err != nil {
		if a.lg != nil {
			a.lg.Warn("中继来源无法解析，已忽略", "from", ev.From)
		}
		return
	}
	if a.sessionOf(ev.TransferID) != nil {
		return // 重复的 OPEN：同一条中继不会开两次
	}
	sess := newRelaySession(from, ev.TransferID, a.port)
	a.putSession(sess)
	go a.pump(sess)
	if a.lg != nil {
		a.lg.Info("收到服务端兜底中继", "from", from.String(), "file", ev.FileName)
	}
}

// feed 把中继数据解回内层帧，交给会话自己的处理协程。
func (a *RelayApp) feed(ev ports.RelayEvent) {
	sess := a.sessionOf(ev.TransferID)
	if sess == nil {
		return
	}
	f, err := protocol.DecodeFrame(ev.Data)
	if err != nil {
		if a.lg != nil {
			a.lg.Warn("中继数据无法解析", "transfer_id", ev.TransferID, "err", err)
		}
		return
	}
	sess.push(f)
}

// drop 关闭会话（中继结束或被中止）。
func (a *RelayApp) drop(ev ports.RelayEvent) {
	sess := a.sessionOf(ev.TransferID)
	if sess == nil {
		return
	}
	a.removeSession(ev.TransferID)
	sess.shutdown(ev.Reason)
}

// pump 是会话的读循环：把收到的帧交给 Router 分发。
//
// 与 TCP 接入循环同构 —— 中继只是换了一条路，帧的语义完全一样。
func (a *RelayApp) pump(sess *relaySession) {
	defer a.removeSession(sess.transferID)
	for {
		f, err := sess.Recv()
		if err != nil {
			sess.shutdown("")
			return
		}
		if a.router != nil {
			a.router.Handle(sess, f)
		}
	}
}

func (a *RelayApp) putSession(sess *relaySession) {
	a.mu.Lock()
	a.sessions[sess.transferID] = sess
	a.mu.Unlock()
}

func (a *RelayApp) removeSession(id string) {
	a.mu.Lock()
	delete(a.sessions, id)
	a.mu.Unlock()
}

func (a *RelayApp) sessionOf(id string) *relaySession {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.sessions[id]
}

// relaySession 是一条中继会话（收发两侧共用同一实现）。
type relaySession struct {
	peerID     identity.NodeID
	transferID string
	port       ports.RelayPort

	frames chan protocol.Frame
	closed chan struct{}
	once   sync.Once
	reason string
	mu     sync.Mutex
}

func newRelaySession(peerID identity.NodeID, transferID string, port ports.RelayPort) *relaySession {
	return &relaySession{
		peerID:     peerID,
		transferID: transferID,
		port:       port,
		frames:     make(chan protocol.Frame, 32),
		closed:     make(chan struct{}),
	}
}

func (s *relaySession) PeerID() identity.NodeID { return s.peerID }

// RTT 恒为 0：中继的往返要经服务端两跳，测出来的值没有参考意义，
// 而滑动窗口用它做自适应（见 transfer 的窗口逻辑）——0 表示「不缩窗口」。
func (s *relaySession) RTT() time.Duration { return 0 }

// Send 把一帧包成中继数据发出去。
func (s *relaySession) Send(f protocol.Frame) error {
	if s.isClosed() {
		return errors.New("relay: 会话已关闭")
	}
	return s.port.SendRelayData(context.Background(), s.transferID, protocol.EncodeFrame(f))
}

// Recv 阻塞等待下一帧。
func (s *relaySession) Recv() (protocol.Frame, error) {
	select {
	case f, ok := <-s.frames:
		if !ok {
			return protocol.Frame{}, errors.New("relay: 会话已关闭")
		}
		return f, nil
	case <-s.closed:
		return protocol.Frame{}, errors.New("relay: 会话已关闭")
	}
}

// Close 主动关闭中继。
func (s *relaySession) Close() error {
	s.shutdown("本地已关闭")
	_ = s.port.CloseRelay(context.Background(), s.transferID, "本地已关闭")
	return nil
}

// push 把一帧放进队列（不阻塞调用方）。
//
// 满了就另起一个 goroutine 排队：绝不能丢帧 —— 位图只保证「重传能补齐」，
// 但丢的是 META 就只能整条重来。而这里阻塞的是中继自己的消费协程，
// 不是服务端的读循环。
func (s *relaySession) push(f protocol.Frame) {
	select {
	case s.frames <- f:
	default:
		go func() {
			defer func() { _ = recover() }()
			select {
			case s.frames <- f:
			case <-s.closed:
			}
		}()
	}
}

func (s *relaySession) shutdown(reason string) {
	s.once.Do(func() {
		s.mu.Lock()
		s.reason = reason
		s.mu.Unlock()
		close(s.closed)
	})
}

func (s *relaySession) isClosed() bool {
	select {
	case <-s.closed:
		return true
	default:
		return false
	}
}
