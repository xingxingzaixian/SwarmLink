// Package bootstrap 是【唯一的组合根】。
//
// 架构书 3.1 第 4 点：所有 new 具体适配器、注入依赖、启动 goroutine 都发生在这里；
// 业务代码里不允许出现 sqlite.New(...)（红线 R3 由 CI 检查）。
//
// CLI 与 GUI 共享本包，因此二者跑的是同一条装配路径 ——
// 在 CLI 上验证过的链路，GUI 上必然也通。
package bootstrap

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/swarmlink/swarmlink/internal/adapters/config"
	"github.com/swarmlink/swarmlink/internal/adapters/downloadsite"
	"github.com/swarmlink/swarmlink/internal/adapters/filesink"
	"github.com/swarmlink/swarmlink/internal/adapters/keystore"
	"github.com/swarmlink/swarmlink/internal/adapters/net/swc"
	"github.com/swarmlink/swarmlink/internal/adapters/net/tcp"
	"github.com/swarmlink/swarmlink/internal/adapters/net/udp"
	"github.com/swarmlink/swarmlink/internal/adapters/selfupdate"
	"github.com/swarmlink/swarmlink/internal/adapters/store/mem"
	"github.com/swarmlink/swarmlink/internal/adapters/store/sqlite"
	"github.com/swarmlink/swarmlink/internal/app"
	"github.com/swarmlink/swarmlink/internal/domain/identity"
	"github.com/swarmlink/swarmlink/internal/domain/peer"
	"github.com/swarmlink/swarmlink/internal/domain/ports"
	"github.com/swarmlink/swarmlink/internal/infra/clock"
	"github.com/swarmlink/swarmlink/internal/infra/diskspace"
	"github.com/swarmlink/swarmlink/internal/infra/eventbus"
	"github.com/swarmlink/swarmlink/internal/version"
)

// Options 是装配参数。零值即「用配置文件的默认值」。
type Options struct {
	Name        string
	DataDir     string
	DownloadDir string
	// TCPPort/UDPPort 为 -1 表示沿用配置值；0 表示由系统分配。
	TCPPort int
	UDPPort int
	// UseMem=true 时不落盘（试验/测试用）。
	UseMem bool
	// SeedOnly=true 关闭自动广播发现，只用种子。
	SeedOnly bool
	// ExtraSeeds 是命令行/UI 额外追加的种子。
	ExtraSeeds []peer.SeedAddr
	Level      slog.Level
	// LogWriter 是额外的日志落点（通常是一个已打开的日志文件）。
	//
	// 为什么由外层传进来而不是这里自己开：GUI 入口已经为「启动失败弹窗」
	// 与「关于」页准备好同一个日志文件句柄，日志只有一份时用户才不用猜
	// 「到底是哪个文件」。nil = 只写 stderr（CLI 模式有控制台，够用）。
	LogWriter io.Writer
}

// Node 是一个装配完成、已经跑起来的节点。
type Node struct {
	KP        *identity.KeyPair
	Cfg       *config.Config
	ConfigDir string

	Bus *eventbus.Bus
	// Clk 暴露给事件桥使用（节流需要可控时钟）。
	Clk ports.Clock

	Conn     *tcp.Manager
	BC       *udp.Broadcaster
	Registry *udp.Registry
	Sink     *filesink.Sink

	Messages   ports.ChatStore
	Transfers  ports.TransferRepo
	Groups     ports.GroupRepo
	Deliveries ports.GroupDeliveryRepo
	PeerDir    ports.PeerDirectory
	Shares     ports.ShareRepo
	// Cursors 是服务端离线消息的同步游标（C-01）。
	Cursors ports.ServerCursorStore

	PeerApp     *app.PeerApp
	ChatApp     *app.ChatApp
	GroupApp    *app.GroupApp
	TransferApp *app.TransferApp
	ShareApp    *app.ShareApp
	HostingApp  *app.HostingApp
	DiscApp     *app.DiscoveryApp
	UpdateApp   *app.UpdateApp
	PresenceApp *app.PresenceApp
	// ServerApp 持有服务端策略与接入状态（C-07/C-08）。
	ServerApp *app.ServerApp
	// RelayApp 管理服务端兜底中继（C-06）。
	RelayApp *app.RelayApp
	// Credentials 是凭据存储（服务端令牌，C-10）。
	Credentials ports.CredentialStore
	Router      *app.Router
	// DownloadPage 是「局域网客户端下载页」：别人用浏览器打开就能下载安装包。
	// 它是附加能力，起不来（端口被占）不影响客户端本身。
	DownloadPage *downloadsite.Server

	TCPPort    int
	UDPPort    int
	SelfSubnet string
	Ifaces     []string

	// Notices 是端口回退等需要提示用户的非致命信息。
	Notices []string

	closers []func()
}

// Start 完成全部装配并启动后台循环。
func Start(ctx context.Context, opts Options) (*Node, error) {
	// ---------------------------------------------------------------- 配置
	dir := opts.DataDir
	if dir == "" {
		d, err := config.Dir()
		if err != nil {
			return nil, err
		}
		dir = d
	}
	// 身份托管目录与数据目录【无关】；返回空串表示禁用（便携模式 / 两者重合 / 平台无机器级位置）。
	// 为什么要在这里解析而不是让 keystore 自己去问 config：adapters 之间禁止互引（R2）。
	vaultDir := config.VaultDir(dir)
	cfg, err := config.Load(dir)
	if err != nil {
		return nil, err
	}
	if opts.Name != "" {
		cfg.General.DisplayName = opts.Name
	}
	if opts.DownloadDir != "" {
		cfg.Download.DefaultDir = opts.DownloadDir
	}
	if opts.TCPPort >= 0 {
		cfg.Network.TCPPort = opts.TCPPort
	}
	if opts.UDPPort >= 0 {
		cfg.Network.UDPPort = opts.UDPPort
	}
	if opts.SeedOnly {
		cfg.Network.InterfaceMode = "seed_only"
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	// ---------------------------------------------------------------- 身份
	res, err := keystore.LoadOrCreate(dir, vaultDir)
	if err != nil {
		return nil, err
	}
	kp := res.KeyPair
	lg := newLogger(opts.Level, kp.NodeID().String(), opts.LogWriter)
	// vaultDir == "" 有四种原因（便携 / 与数据目录重合 / 平台无机器级位置 / env 被设成数据目录），
	// 其中最后一种最容易被踩，而排查「换了数据目录身份为什么没恢复」时它几乎不留线索。
	if vaultDir == "" && strings.TrimSpace(os.Getenv(config.EnvVaultDir)) != "" {
		lg.Warn("身份托管已禁用：SWARMLINK_VAULT_DIR 与数据目录重合", "data_dir", dir)
	}
	if res.Notice != "" {
		// 当前只有日志这一个呈现面（设计文档「非目标」里排除了启动通知 UI）。
		// 这条日志是「用户突然换了身份」时唯一能查到原因的地方，措辞要能自解释。
		lg.Warn("identity notice", "notice", res.Notice, "restored", res.Restored)
	}

	n := &Node{KP: kp, Cfg: cfg, ConfigDir: dir}
	clk := clock.New()
	bus := eventbus.New()
	n.Bus = bus
	n.Clk = clk

	// ---------------------------------------------------------------- 存储
	if opts.UseMem {
		m := mem.NewMessages(clk)
		n.Messages, n.Transfers, n.Cursors = m, m, m
		n.Groups = mem.NewGroups()
		n.Deliveries = mem.NewGroupDeliveries()
		n.PeerDir = mem.NewPeers(clk)
		n.Shares = mem.NewShares()
	} else {
		dbPath := config.DBPath(dir)
		if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
			return nil, err
		}
		db, err := sqlite.Open(dbPath)
		if err != nil {
			return nil, err
		}
		n.closers = append(n.closers, func() { _ = db.Close() })
		msgs := sqlite.NewMessages(db)
		n.Messages, n.Cursors = msgs, msgs
		n.Transfers = sqlite.NewTransfers(db)
		n.Groups = sqlite.NewGroups(db)
		n.Deliveries = sqlite.NewGroupDeliveries(db)

		// 传输记录清理放在【启动】时，而不是退出时 ——
		// 异常退出根本走不到退出逻辑，而这张表是应用里唯一持续膨胀的东西。
		// 配置写 0 时回落到默认值：否则一次手误就会把历史全清掉。
		keep := cfg.Transfer.HistoryKeep
		if keep <= 0 {
			keep = 50
		}
		ttl := cfg.Transfer.HistoryTTL.Std()
		if ttl <= 0 {
			ttl = 7 * 24 * time.Hour
		}
		if purged, err := n.Transfers.PurgeFinished(keep, time.Now().Add(-ttl)); err != nil {
			n.Notices = append(n.Notices, fmt.Sprintf("传输记录清理失败：%v", err))
		} else if purged > 0 {
			n.Notices = append(n.Notices, fmt.Sprintf("已清理 %d 条过期传输记录", purged))
		}
		n.PeerDir = sqlite.NewPeers(db, clk)
		n.Shares = sqlite.NewShares(db)
	}

	// ---------------------------------------------------------------- 落盘
	sink, err := filesink.New(cfg.Download.DefaultDir)
	if err != nil {
		n.Close()
		return nil, err
	}
	n.Sink = sink

	// ---------------------------------------------------------------- 网络
	policy := tcp.DefaultPolicy()
	policy.MaxDialConcurrency = cfg.Connection.MaxDialConcurrency
	policy.MaxActiveConns = cfg.Connection.MaxActiveConns
	policy.IdleTimeout = cfg.Connection.IdleConnTimeout.Std()

	hcfg := tcp.DefaultHandshakeConfig()
	hcfg.DisplayName = cfg.General.DisplayName
	hcfg.MaxChunkSize = int(cfg.Transfer.ChunkSize)
	hcfg.WindowSize = cfg.Transfer.WindowSize
	hcfg.RequireAuth = cfg.Security.RequireAuth

	conn := tcp.NewManager(kp, hcfg, policy, clk, lg, bus, nil)
	n.Conn = conn

	actualTCP, notice, err := startTCP(ctx, conn, cfg.Network.TCPPort, cfg.Network.PortFallbackRange)
	if err != nil {
		n.Close()
		return nil, err
	}
	n.TCPPort = actualTCP
	if notice != "" {
		n.Notices = append(n.Notices, notice)
	}

	bcCfg := udp.DefaultConfig()
	bcCfg.DisplayName = cfg.General.DisplayName
	bcCfg.TCPPort = uint16(actualTCP)
	bcCfg.AnnounceInterval = cfg.Discovery.AnnounceInterval.Std()
	bcCfg.AllowInterfaces = cfg.Network.AllowInterfaces
	bcCfg.DenyInterfaces = cfg.Network.DenyInterfaces
	bcCfg.EnableMulticast = cfg.Network.EnableMulticast
	bcCfg.SeedOnly = cfg.Network.InterfaceMode == "seed_only"
	// 应用版本随通告传播（局域网更新用）。不参与签名，旧端忽略该字段。
	bcCfg.AppVersion = version.Version

	bc := udp.NewBroadcaster(kp, bcCfg, clk, lg)
	n.BC = bc

	peerApp := app.NewPeerApp(kp.NodeID(), n.PeerDir, bus, clk, cfg.Discovery.PeerTTL.Std(), lg)
	n.PeerApp = peerApp
	// Sweep 需要知道「是否仍有活动会话」，才能把 TTL 兜底从 discovered 扩展到 online。
	peerApp.SetConnLookup(n.Conn)

	// 启动边界：清空上次运行残留的「在线」。
	//
	// 进程刚起来不可能有已握手的会话，目录里的 online 一律不可信（ADR-009）。不清零会
	// 复现「A 重启后，已离线的 B 仍显示在线」—— B 的离线事件在 A 离线期间永远到不了本机，
	// 只能靠这里 + 下一次 TTL 兜底纠正。放在 startBroadcast 之前，避免与入站 announce 竞争。
	if cleared, err := n.PeerDir.ResetLiveness(); err != nil {
		lg.Warn("清除残留在线状态失败", "err", err)
	} else if cleared > 0 {
		lg.Info("已清除上次运行残留的在线状态", "count", cleared)
	}

	if err := startBroadcast(ctx, bc, cfg.Network.UDPPort, cfg.Network.PortFallbackRange, peerApp); err != nil {
		n.Close()
		return nil, err
	}
	n.UDPPort = bc.UDPPort()
	if cfg.Network.UDPPort != 0 && n.UDPPort != cfg.Network.UDPPort {
		n.Notices = append(n.Notices, fmt.Sprintf(
			"UDP %d 被占用，已回退到 %d（对端从 announce 学习，无需配置）",
			cfg.Network.UDPPort, n.UDPPort))
	}
	for _, i := range bc.Interfaces() {
		n.Ifaces = append(n.Ifaces, fmt.Sprintf("%s(%s)", i.Name, i.SubnetString()))
		if n.SelfSubnet == "" {
			n.SelfSubnet = i.SubnetString()
		}
	}

	// ---------------------------------------------------------------- 应用层
	n.ChatApp = app.NewChatApp(kp.NodeID(), n.Messages, conn, n.PeerDir, bus, clk, lg)
	n.GroupApp = app.NewGroupApp(kp.NodeID(), kp, n.Groups, n.Messages, n.Deliveries, conn, n.PeerDir, bus, clk, lg)
	// 群消息与单聊共用 TypeChatAck：把群 ACK 从 ChatApp 委派到 GroupApp（按成员记账）。
	n.ChatApp.GroupAck = n.GroupApp.HandleGroupAck
	n.TransferApp = app.NewTransferApp(kp.NodeID(), n.Transfers, sink, conn, n.PeerDir, bus, clk, lg)
	n.TransferApp.MaxConcurrent = cfg.Transfer.MaxConcurrent
	n.TransferApp.ChunkSize = cfg.Transfer.ChunkSize
	n.TransferApp.WindowSize = cfg.Transfer.WindowSize
	n.TransferApp.BitmapFlushInterval = cfg.Transfer.BitmapFlushInterval.Std()
	n.TransferApp.MaxFileSize = cfg.Transfer.MaxFileSize
	n.TransferApp.MaxRetries = cfg.Transfer.MaxRetries
	n.TransferApp.DiskFree = diskspace.FreeBytes

	// 文件共享（FR-14）：仓储在上面按存储分支装配，这里组装应用。
	n.ShareApp = app.NewShareApp(
		kp.NodeID(), n.Shares, n.PeerDir, n.Groups, n.TransferApp, bus, clk, lg)
	// 昵称走回调而不是快照：用户改了昵称之后重发的摘要不该还挂着旧名。
	n.ShareApp.SelfName = func() string { return cfg.General.DisplayName }
	// 发布/取消后立刻广播一次：广播周期是 45 秒，等下一轮用户会以为没生效。
	n.ShareApp.Announce = bc.AnnounceNow
	// 内容托管（C-03/C-04）：托管入口与「共享方离线时的回源下载」。
	// 与 ChatApp/ShareApp 共用同一个服务端客户端实例（一条连接、一个身份）。
	n.HostingApp = app.NewHostingApp(n.ShareApp, clk, bus, lg)

	// 服务端策略与接入状态（C-07/C-08）。
	//
	// 必须先于 PresenceApp 构造：后者把状态直接写进它，而策略的消费者
	// （传输 / 共享 / 托管）在这里就拿到查询入口 —— 都是闭包，
	// 策略晚到也能读到最新值，不需要重新装配。
	n.ServerApp = app.NewServerApp(clk, bus, lg)
	n.TransferApp.ServerPolicy = n.ServerApp.PolicySource()
	n.ShareApp.ServerPolicy = n.ServerApp.PolicySource()
	n.HostingApp.ServerPolicy = n.ServerApp.PolicySource()
	// 广播携带本机共享摘要（旧版本客户端会忽略它，见 peer.Announcement.Shares）。
	bc.SetSharesFunc(n.ShareApp.Summaries)
	n.ShareApp.Start(ctx)

	seedAddrs, seedErrs := cfg.SeedAddrs()
	seedAddrs = append(seedAddrs, opts.ExtraSeeds...)
	n.Notices = append(n.Notices, formatSeedErrs(seedErrs)...)

	registry := udp.NewRegistry(seedAddrs, clk)
	n.Registry = registry
	prober := &udp.Prober{Timeout: cfg.Discovery.Seeds.ProbeTimeout.Std()}

	n.DiscApp = app.NewDiscoveryApp(kp.NodeID(), peerApp, n.PeerDir, conn, registry, prober, bus, clk, lg)
	n.DiscApp.LocalEpoch = bc.Epoch
	n.DiscApp.RefreshInterval = cfg.Discovery.Seeds.RefreshInterval.Std()
	n.DiscApp.SeedsPerRefresh = cfg.Discovery.Seeds.SeedsPerRefresh
	n.DiscApp.MaxEntries = cfg.Discovery.MaxPeerListSize

	// 局域网更新：从版本更高的邻居拉安装包。
	//
	// 配置通过回调注入而不是快照：用户关掉开关后必须【立刻】停止拉取，
	// 而不是等下次重启（那意味着他关掉之后机器还在偷偷下载安装包）。
	n.UpdateApp = app.NewUpdateApp(kp.NodeID(), n.PeerDir, n.TransferApp, dir, clk, lg)
	n.UpdateApp.Settings = func() app.UpdateSettings {
		return app.UpdateSettings{
			Enabled:          cfg.Update.LANEnabled,
			Mode:             cfg.Update.Mode,
			AutoInstallAfter: cfg.Update.AutoInstallAfter.Std(),
		}
	}
	// 有传输在跑时不重启：更新最多晚半小时，而打断一次几十 MB 的传输
	// 是用户无法接受的（尤其是「马上就好了」的那一刻）。
	n.UpdateApp.Busy = func() bool { return n.TransferApp.ActiveJobs() > 0 }
	n.UpdateApp.Launch = selfupdate.Launch

	n.Router = app.NewRouter(
		n.ChatApp, n.GroupApp, n.TransferApp, n.DiscApp, peerApp, n.ShareApp, n.UpdateApp, lg)
	conn.SetHandler(n.Router.Handle)

	peerApp.Start()
	n.ChatApp.Start(ctx)
	n.DiscApp.Start(ctx)

	// 群名册同步：peer.online / peer.discovered 时推送与拉取，另有 60s 抽查兜底。
	// 少了它，「离线成员错过一次变更」就永久错过了 —— 被移出者仍以为在群里，
	// 被加入者连群都不存在（ADR-012 Decision §6）。
	n.GroupApp.Start(ctx)
	// 群主给自己名下的每个群重签一次名册：覆盖 RosterSig 布局变更的存量代价。
	// 放在这里而不是让用户手工触发，是因为「升级后旧签名验不过」必须自动消失。
	for _, g := range n.Groups.List() {
		if g.OwnerID != kp.NodeID() {
			continue
		}
		if _, err := n.GroupApp.Resign(ctx, g.ID); err != nil {
			lg.Warn("群名册重签失败", "group_id", g.ID, "err", err)
		}
	}

	// 文件传输的等待重试：对端上线（peer.online / peer.discovered）是主触发源，
	// Recover 负责收尾上次运行留下的任务并立刻试一轮等待中的那些。
	n.TransferApp.Start(ctx)
	n.TransferApp.Recover(ctx)

	// 更新的后台循环：结算「上次是不是装成功了」，然后按 60s / 10min 节奏检查。
	n.UpdateApp.Start(ctx)

	// 局域网客户端下载页：新机器/重装的同事用浏览器打开一个地址就能取安装包，
	// 不必先有客户端、也不必用 U 盘拷。
	//
	// 起不来（端口被占）只记一条提示、不终止启动：它是附加能力，
	// 客户端本身的聊天与传输与它无关。
	n.DownloadPage = downloadsite.New(downloadsite.Options{
		Enabled:     cfg.DownloadPage.Enabled,
		Port:        cfg.DownloadPage.Port,
		Fallback:    cfg.Network.PortFallbackRange,
		DisplayName: func() string { return cfg.General.DisplayName },
		// 每次访问现取：安装包可能在运行期被推进来（局域网更新）或被清掉。
		Installer: func() (downloadsite.Installer, bool) {
			pkg, ok := n.UpdateApp.LocalInstaller()
			if !ok {
				return downloadsite.Installer{}, false
			}
			return downloadsite.Installer{
				Path:     pkg.Path,
				Version:  pkg.Version,
				FileName: pkg.FileName,
				Size:     pkg.Size,
				SHA256:   pkg.SHA256,
			}, true
		},
		Log: lg,
	})
	if err := n.DownloadPage.Start(ctx); err != nil {
		n.Notices = append(n.Notices, err.Error())
	}
	n.closers = append(n.closers, n.DownloadPage.Stop)

	// 服务端增强版：自动发现 + 上报（FR-C-01/02）+ 离线消息（C-01）。
	//
	// 与 P2P 完全并行：内网没有服务端是常态，这里任何失败都只写日志，
	// 绝不让 Start 失败（产品底线：增强不可用不影响基础能力）。
	//
	// 同一个 Client 实例既做上报也做离线消息：两者必须共用一条 TCP 连接，
	// 否则同一条消息会有两条会话、两套游标，服务端也会看到两个「同一身份」。
	srv := swc.New()
	srv.Log = lg
	srv.Cursors = n.Cursors
	srv.Handler = n.ChatApp.HandleServerMessage
	// 策略与授权（C-07）：三处下发（HELLO_ACK / AUTH_ACK / SYNC_RESP）都进这里。
	srv.OnInfo = n.ServerApp.OnServerInfo
	n.ChatApp.SetServer(srv)
	// 群广播（C-05）：同一回调按 group_id 转交给 GroupApp 落库。
	n.ChatApp.SetGroupServer(n.GroupApp.HandleServerMessage)
	// Groups 用回调而不是快照：订阅跟着连接走，重连后必须按最新的群列表
	// 重新订阅，否则「跨网段实时」会退化回 30s 一次的 SYNC 轮询。
	srv.Groups = func() []string {
		list := n.GroupApp.List()
		ids := make([]string, 0, len(list))
		for _, g := range list {
			if g.IsDissolved() {
				continue
			}
			ids = append(ids, g.ID)
		}
		return ids
	}
	n.GroupApp.SetRelay(srv)

	// 兜底中继（C-06）与服务端目录（C-09）。
	//
	// 中继必须在 Router 之后建（Router 已在上一步建好）：它把收到的中继数据
	// 解回传输帧，再交给同一个 Router 分发 —— 位图、重试、落盘校验全部复用。
	n.RelayApp = app.NewRelayApp(kp.NodeID(), srv, n.Router, n.ServerApp.PolicySource(), bus, lg)
	n.TransferApp.Relay = n.RelayApp
	srv.OnRelay = n.RelayApp.HandleRelay
	// 服务端目录只是发现的补充：合并进本地目录，来源标成 gossip
	//（不计入「同网段邻居」—— 那只认广播/组播这类本地链路证据）。
	srv.OnPeers = func(peers []ports.ServerPeer) {
		if written := n.DiscApp.MergeServerPeers(peers); written > 0 && lg != nil {
			lg.Debug("已合并服务端目录", "count", written)
		}
	}
	n.RelayApp.Start(ctx)
	// 共享索引托管（C-02）：同一条连接、同一个身份。
	// ShareApp.Start 已经先启动过拉取循环（那时还没有托管通道），
	// 循环内每次都会重新判断，所以注入顺序不影响最终生效。
	n.ShareApp.SetServer(srv)
	// 内容托管（C-03/C-04）：上传与回源下载走同一条连接。
	n.ShareApp.SetBlobHost(srv)
	n.HostingApp.SetBlobHost(srv)
	n.PresenceApp = app.NewPresenceApp(kp.NodeID(), srv, clk, lg)
	// 凭据存储（C-10）：服务端令牌存在系统凭据里，不进 config.toml。
	n.Credentials = keystore.NewStore(dir)
	// 令牌的取值顺序：系统凭据（用户在设置页录入）→ 环境变量 → 配置文件。
	// 前者优先，因为它是用户【刚刚】在界面上填的那一份。
	n.PresenceApp.Token = func() string {
		if b, err := n.Credentials.Get(ports.CredentialServerToken); err == nil && len(b) > 0 {
			return string(b)
		}
		return cfg.ServerToken()
	}
	// 固定指纹（C-10）：非空时只接受这个指纹的服务端。
	srv.ExpectFingerprint = func() string { return cfg.Server.Fingerprint }
	n.PresenceApp.Info = func() ports.PresenceInfo {
		// 昵称走回调：用户改名后下一次上报立即生效。
		return ports.PresenceInfo{
			ClientID: kp.NodeID().String(),
			Nickname: cfg.General.DisplayName,
			Version:  version.Version,
			OS:       runtime.GOOS + "/" + runtime.GOARCH,
			// group_msg 是 M4 新增能力：声明了它，服务端才知道这群客户端
			// 能处理 GROUP_MSG / 离线补齐里的群消息。
			Caps: []string{"offline_msg", "share_index", "group_msg"},
		}
	}
	// 接入状态写进 ServerApp（设置页与自检的展示来源），
	// 策略里的心跳间隔回灌给接入循环（服务端策略优先于本地配置）。
	n.PresenceApp.Sink = n.ServerApp
	n.ServerApp.SetPolicyHook(n.PresenceApp.SetPolicy)

	n.PresenceApp.Apply(app.PresenceConfig{
		Enabled:       cfg.Server.Enabled,
		Addr:          cfg.Server.Addr,
		AutoDiscover:  cfg.Server.AutoDiscover,
		DiscoverAddrs: cfg.Server.DiscoverAddrs,
		Token:         cfg.ServerToken(),
		Interval:      cfg.Server.Interval.Std(),
		TLS:           cfg.Server.TLS,
	})
	n.PresenceApp.Start(ctx)

	// 后台维护：目录 TTL、outbox 重发、空闲连接回收。
	// 不用真实定时器驱动领域逻辑，而是让 App 暴露 Sweep() 由这里统一节拍。
	stop := make(chan struct{})
	go func() {
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-stop:
				return
			case <-t.C:
				peerApp.Sweep()
				n.ChatApp.SweepOutbox(ctx)
				n.GroupApp.SweepOutbox(ctx)
				n.TransferApp.SweepWaiting(ctx)
			}
		}
	}()
	n.closers = append(n.closers, func() { close(stop) })

	return n, nil
}

// Close 关闭全部资源（幂等由各组件自己保证）。
func (n *Node) Close() {
	if n.Conn != nil {
		n.Conn.Stop()
	}
	if n.BC != nil {
		_ = n.BC.Stop()
	}
	for i := len(n.closers) - 1; i >= 0; i-- {
		n.closers[i]()
	}
	n.closers = nil
}

// startTCP 按 ADR-008 处理端口占用：2425 → 2426 …（0 表示交给系统分配）。
func startTCP(ctx context.Context, mgr *tcp.Manager, base, fallback int) (int, string, error) {
	if base == 0 {
		addr, err := mgr.Start(ctx, "0.0.0.0:0")
		if err != nil {
			return 0, "", err
		}
		return portOf(addr), "", nil
	}
	if fallback < 1 {
		fallback = 1
	}
	var lastErr error
	for i := 0; i < fallback; i++ {
		port := base + i
		addr, err := mgr.Start(ctx, fmt.Sprintf("0.0.0.0:%d", port))
		if err == nil {
			if i == 0 {
				return portOf(addr), "", nil
			}
			return portOf(addr), fmt.Sprintf("TCP %d 被占用，已回退到 %d", base, port), nil
		}
		lastErr = err
	}
	return 0, "", fmt.Errorf("TCP 端口 %d..%d 全部被占用: %w", base, base+fallback-1, lastErr)
}

// defaultUDPPort 是 ADR-008 的基准发现端口。
//
// udp_port=0 必须落到它，而不是交给系统随机分配：广播发现要求收发双方
// 落在【同一个】端口上，而 ANNOUNCE 携带的端口只对单播有用 ——
// 随机端口意味着两台机器几乎必然错开，广播就永远收不到对方的 ANNOUNCE。
// （TCP 的 0=系统分配是安全的：对端从 announce 学到实际端口再拨号。）
const defaultUDPPort = 2425

func startBroadcast(ctx context.Context, bc *udp.Broadcaster, base, fallback int, peerApp *app.PeerApp) error {
	sink := func(an peer.Announcement) { _ = peerApp.OnAnnouncement(an) }

	if base == 0 {
		base = defaultUDPPort
	}
	if fallback < 1 {
		fallback = 1
	}

	// 广播目标覆盖整个回退区间：即便某台机器因 2425 被占而落在 2426，
	// 其他节点按 2425..2434 广播它也收得到 —— 这才兑现了
	// 「对端从 announce 学习、无需配置端口」对发现场景的承诺。
	ports := make([]int, 0, fallback)
	for i := 0; i < fallback; i++ {
		ports = append(ports, base+i)
	}
	bc.SetAnnouncePorts(ports)

	var lastErr error
	for i := 0; i < fallback; i++ {
		bc.SetUDPPort(base + i)
		if err := bc.Start(ctx, sink); err == nil {
			return nil
		} else {
			lastErr = err
		}
	}
	return fmt.Errorf("UDP 端口 %d..%d 全部被占用: %w", base, base+fallback-1, lastErr)
}

func portOf(addr string) int {
	i := strings.LastIndexByte(addr, ':')
	if i < 0 {
		return 0
	}
	var p int
	_, _ = fmt.Sscanf(addr[i+1:], "%d", &p)
	return p
}

func formatSeedErrs(errs []error) []string {
	out := make([]string, 0, len(errs))
	for _, e := range errs {
		out = append(out, "种子地址格式错误已忽略: "+e.Error())
	}
	return out
}

// newLogger 构造日志器：同时写 stderr 与落盘日志文件。
//
// 为什么必须落盘：GUI 模式下 stderr 没有任何去处（windowsgui 产物没有控制台），
// 于是「客户端连不上服务端」这类问题对用户就只剩一个空状态 —— 既看不到原因，
// 也没法把日志发出来。日志文件是这类问题唯一的证据。
//
// 文件由外层打开并通过 Options.LogWriter 传进来（GUI 的 main 已经有那份句柄，
// 它同时被标准库 log 与「关于」页展示的日志路径使用）。这里不再自己开文件：
// 两个文件会让用户困惑「到底是哪一个」，而排查时这种歧义最费时间。
//
// 写文件失败不影响启动：降级成只写 stderr 即可。
func newLogger(level slog.Level, nodeID string, extra io.Writer) *slog.Logger {
	writers := []io.Writer{os.Stderr}
	if extra != nil {
		writers = append(writers, extra)
	}
	h := slog.NewTextHandler(io.MultiWriter(writers...), &slog.HandlerOptions{Level: level})
	return slog.New(h).With("node_id", nodeID)
}
