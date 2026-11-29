package swc

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/swarmlink/swarmlink/internal/domain/ports"
)

// Client 是增强服务端的接入客户端（探测 + 上报 + 离线消息，C-01）。
//
// 它只依赖标准库与 ports，不触碰本仓的 P2P 连接管理：
// 两条链路各自独立，任何一侧故障都不应拖垮另一侧。
type Client struct {
	TLS          bool
	ProbeTimeout time.Duration
	DialTimeout  time.Duration

	// Handler 处理服务端下发的离线消息（落库）。
	//
	// 返回 nil 表示已持久化，适配器才会回 MSG_ACK；返回错误则保持游标不动，
	// 下次同步重放同一条（落库按 msg_id 幂等，重放不会产生重复消息）。
	Handler func(ports.ServerMessage) error
	// Cursors 持久化「已同步到哪一条」。nil 时游标只存在内存里：
	// 重启后从 0 开始重拉一遍，靠 msg_id 幂等，不会重复展示。
	Cursors ports.ServerCursorStore
	// OnPeers 收到服务端目录时的回调（C-09）。nil = 不关心目录。
	OnPeers func([]ports.ServerPeer)
	// OnRelay 收到中继事件时的回调（C-06）。nil = 不接受兜底中继。
	OnRelay func(ports.RelayEvent)
	// ExpectFingerprint 返回「期望的服务端指纹」（C-10）。
	//
	// 指纹是服务端 Ed25519 公钥的指纹，也就是它的身份。
	// 固定它等于「只认这一台服务端」：发现通告与握手应答里的指纹
	// 只要对不上就拒绝连接 —— 即使对方持有合法私钥，
	// 只要不是被固定的那台（比如换了证书的服务端、或中间人），
	// 都不接受。
	//
	// 做成函数而不是字符串：配置随时可能改（用户在设置页粘贴指纹），
	// 而客户端是长驻对象。
	ExpectFingerprint func() string
	// Groups 返回本机当前所在的群（group_id）。
	//
	// 每次会话建立后都会被调用一次并逐群发 GROUP_SUB：订阅必须跟着
	// 连接走，否则断线重连之后就只剩 30s 一次的 SYNC 补齐，
	// 「跨网段实时」这个能力会静默消失。
	Groups func() []string
	// OnInfo 接收服务端下发的策略与授权（C-07）。
	//
	// 三处都会回调（HELLO_ACK / AUTH_ACK / SYNC_RESP），应用层按「后到的覆盖」
	// 处理即可：服务端每次下发的都是完整快照，不是增量。
	OnInfo func(ports.ServerPolicy, ports.ServerLicense)
	// Log 是可选日志器。
	Log *slog.Logger

	// 会话态（见 offline.go）：同一时刻只维护一条连接。
	mu      sync.Mutex
	conn    net.Conn
	pending map[string]chan sendOutcome
	cursor  int64
	writeMu sync.Mutex

	// 共享索引托管（见 share.go）：请求与应答按 share_id 关联；
	// 清单/删除的应答不带关联键，只能串行化（单飞）。
	shareMu     sync.Mutex
	publishWait map[string]chan sharePublishOutcome
	indexWait   map[string]chan shareIndexOutcome
	listWait    chan shareListOutcome
	removeWait  chan error
	listMu      sync.Mutex
	removeMu    sync.Mutex

	// 内容托管（见 blob.go）：上传类应答按 hash 或单飞配对；
	// 下载是一问一答的推流，全连接同时只允许一个。
	blobMu      sync.Mutex
	initWait    map[string]chan blobInitOutcome
	finishWait  chan blobFinishOutcome
	releaseWait chan blobReleaseOutcome
	usageWait   chan ports.BlobUsage
	finishMu    sync.Mutex
	releaseMu   sync.Mutex
	usageMu     sync.Mutex
	getMu       sync.Mutex
	activeGet   chan blobEvent
	getOpen     bool

	// 群广播（见 group.go）：名册按 group_id 配对、扇出结果按 msg_id 配对。
	groupMu     sync.Mutex
	membersWait map[string]chan groupMembersOutcome
	sendWait    map[string]chan groupSendOutcome

	// 中继受理结果按 transfer_id 配对（见 relay.go）。
	relayMu   sync.Mutex
	relayWait map[string]chan relayOpenOutcome
}

// New 返回带默认超时的客户端。
func New() *Client {
	return &Client{
		ProbeTimeout: 1500 * time.Millisecond,
		DialTimeout:  5 * time.Second,
		publishWait:  make(map[string]chan sharePublishOutcome),
		indexWait:    make(map[string]chan shareIndexOutcome),
		initWait:     make(map[string]chan blobInitOutcome),
		membersWait:  make(map[string]chan groupMembersOutcome),
		sendWait:     make(map[string]chan groupSendOutcome),
		relayWait:    make(map[string]chan relayOpenOutcome),
	}
}

// Probe 发送 SWAN 探测并校验通告签名。
//
// 【必须用未连接的 UDP socket】—— 这是本函数最容易写错的地方：
//
// connected socket（net.Dialer.DialContext("udp", …)）只接受「来自目标地址」的报文。
// 而服务端对探测的应答是【单播】：源地址是服务端自己，目的地址是我们的源端口。
// 目标地址是广播 255.255.255.255 时，源地址与之不同 → 内核直接丢弃 →
// 「同网段自动发现永远超时」，而手填 TCP 地址却一切正常（那条路不经过 UDP）。
//
// 症状极具迷惑性：看起来像网络/防火墙问题，实际上地址根本收不到。
func (c *Client) Probe(ctx context.Context, discoverAddr string) (ports.ServerEndpoint, error) {
	var ep ports.ServerEndpoint
	timeout := c.ProbeTimeout
	if timeout <= 0 {
		timeout = 1500 * time.Millisecond
	}
	host, portStr, err := net.SplitHostPort(discoverAddr)
	if err != nil {
		return ep, fmt.Errorf("swc: probe %s: %w", discoverAddr, err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		return ep, fmt.Errorf("swc: probe %s: %w", discoverAddr, err)
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return ep, fmt.Errorf("swc: probe %s: 非法地址", discoverAddr)
	}

	pc, err := net.ListenPacket("udp", ":0")
	if err != nil {
		return ep, fmt.Errorf("swc: probe %s: %w", discoverAddr, err)
	}
	defer pc.Close()
	deadline := time.Now().Add(timeout)
	_ = pc.SetDeadline(deadline)

	req, err := encodeUDP(udpTypeDiscover, discover{ClientID: "probe", Version: "probe"})
	if err != nil {
		return ep, err
	}
	if _, err := pc.WriteTo(req, &net.UDPAddr{IP: ip, Port: port}); err != nil {
		return ep, fmt.Errorf("swc: probe %s: %w", discoverAddr, err)
	}
	buf := make([]byte, 64<<10)
	n, from, err := pc.ReadFrom(buf)
	if err != nil {
		// 网段里没有服务端是常态，不做重试（由 app 层退避）。
		return ep, fmt.Errorf("swc: no server at %s: %w", discoverAddr, err)
	}
	fromAddr := ""
	if from != nil {
		fromAddr = from.String()
	}
	typ, body, err := decodeUDP(buf[:n])
	if err != nil || typ != udpTypeAnnounce {
		return ep, ErrBadFrame
	}
	var a announce
	if err := decode(body, &a); err != nil {
		return ep, err
	}
	if !a.verify() {
		return ep, errors.New("swc: announce signature invalid")
	}
	// 固定指纹（C-10）：签名只能证明「它持有某个私钥」，
	// 固定指纹才能证明「它就是我要的那台服务端」。
	if want := c.expectedFingerprint(); want != "" && !strings.EqualFold(want, a.Fingerprint) {
		return ep, fmt.Errorf("swc: 服务端指纹不匹配（期望 %s，实际 %s）", want, a.Fingerprint)
	}
	addrIP := a.IP
	if addrIP == "" {
		// 服务端留空表示「按报文源地址判定」，这正是本机看到的可达地址。
		// 用应答的来源地址，而不是探测目标：目标是广播地址时它毫无意义。
		if from, _, splitErr := net.SplitHostPort(fromAddr); splitErr == nil {
			addrIP = from
		}
	}
	if addrIP == "" || a.TCPPort <= 0 {
		return ep, errors.New("swc: announce missing address")
	}
	ep = ports.ServerEndpoint{
		Addr:         net.JoinHostPort(addrIP, fmt.Sprint(a.TCPPort)),
		Name:         a.Name,
		ServerID:     a.ServerID,
		Fingerprint:  a.Fingerprint,
		Edition:      a.Edition,
		RequiresAuth: a.RequiresAuth,
	}
	return ep, nil
}

// expectedFingerprint 返回期望的服务端指纹（未固定时为空串）。
func (c *Client) expectedFingerprint() string {
	if c.ExpectFingerprint == nil {
		return ""
	}
	return strings.TrimSpace(c.ExpectFingerprint())
}

// Run 建立会话并保持上报，直到 ctx 取消或连接断开。
func (c *Client) Run(ctx context.Context, ep ports.ServerEndpoint, info ports.PresenceInfo, token string, interval time.Duration) error {
	if interval <= 0 {
		interval = 20 * time.Second
	}
	conn, err := c.dial(ctx, ep.Addr)
	if err != nil {
		return err
	}
	defer conn.Close()

	// 握手阶段用短超时：服务端不接受报文时不能把上报循环卡死。
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	mode := "anonymous"
	if token != "" {
		mode = "token"
	}
	if err := c.write(conn, TypeHello, hello{
		ProtoVersion:  Version,
		ClientID:      info.ClientID,
		ClientVersion: info.Version,
		Nickname:      info.Nickname,
		OS:            info.OS,
		Caps:          info.Caps,
		Enhance:       true,
		AuthToken:     token,
		AuthMode:      mode,
	}); err != nil {
		return err
	}
	var ha helloAck
	if err := readJSON(conn, TypeHelloAck, &ha); err != nil {
		return err
	}
	// 固定指纹（C-10）在这里再核一次：发现通告是 UDP 来的，
	// 而握手应答来自真正的 TCP 对端 —— 两处一致才说明是同一台服务端。
	if want := c.expectedFingerprint(); want != "" && !strings.EqualFold(want, ha.Fingerprint) {
		return fmt.Errorf("swc: 服务端指纹不匹配（期望 %s，实际 %s）", want, ha.Fingerprint)
	}
	// 鉴权前先把策略交上去：被拒时应用层才有 require_tls / allow_anonymous
	// 可用，才能给出「该改哪个开关」的提示而不是一句服务端原文。
	c.reportInfo(ha.Policy, ha.License)

	// 先鉴权、再上报：服务端策略允许关闭「仅上报」接入（allow_presence_only=false），
	// 那种配置下先发 PRESENCE 会被直接拒绝，而先 AUTH 能在任何策略下完成登记。
	if err := c.write(conn, TypeAuth, authReq{Mode: mode, Token: token, ClientID: info.ClientID}); err != nil {
		return err
	}
	var aa authAck
	if err := readJSON(conn, TypeAuthAck, &aa); err != nil {
		return err
	}
	c.reportInfo(aa.Policy, aa.License)
	if !aa.OK {
		// 用 ports 的哨兵包装：应用层据此走「不可重试」的长退避，
		// 而不是像网络抖动那样 2s→60s 反复重连（授权过期时重连一万次也没用）。
		return fmt.Errorf("%w: %s", ports.ErrServerAuthRejected,
			c.authRejectReason(aa.Reason, aa.Policy, mode))
	}
	if err := c.reportPresence(conn, info); err != nil {
		return err
	}
	_ = conn.SetDeadline(time.Time{})

	// 会话已就绪：登记连接（SendOffline 从这里之后才可用），并在退出时撤销。
	c.bind(conn)
	defer c.unbind(conn)
	// 订阅群实时推送：必须在 bind 之后（Connected() 已为真），
	// 且必须在读循环启动前 —— 订阅成功的推送要能被这条连接接住。
	c.subscribeAll(conn)
	// 顺手要一份服务端目录（C-09）：每次会话建立后都要重新拿，
	// 否则目录会停在上一条连接的快照上。
	c.requestPeerListOnConn()

	// 会话期：心跳 + 定期重报（服务端以 presence 刷新 last_seen）+ 离线消息。
	errCh := make(chan error, 1)
	done := make(chan struct{})
	defer close(done)

	// 落库与同步放在主循环处理（不在读循环里做）：读循环一旦被慢速 I/O
	// 拖住，服务端的心跳 ACK 与 BYE 就都读不到了。
	deliverCh := make(chan serverMessage, 128)
	syncCh := make(chan syncResp, 4)

	go func() {
		for {
			_ = conn.SetReadDeadline(time.Now().Add(interval*3 + 10*time.Second))
			f, err := ReadFrame(conn)
			if err != nil {
				errCh <- err
				return
			}
			switch f.Type {
			case TypeError:
				var e errorPayload
				_ = decode(f.Payload, &e)
				// 会话期的 ERROR 是「上一条请求失败」，不是「连接不可用」：
				// 服务端发完错误帧仍继续用这条连接（sendError 不关闭会话）。
				// 原来这里直接断连，代价是任何一次可恢复的失败（例如成员在群主
				// 同步名册前发 GROUP_SUB，服务端回 404）都会触发重连 → 重订阅 →
				// 再 404 的死循环，而且重连还会中断正在进行的下载。
				//
				// 断连交给真正的传输错误：读超时、EOF、BAD_FRAME。
				c.log().Warn("服务端返回错误帧（会话继续）", "code", e.Code, "message", e.Message)
			case TypeMsgSendAck:
				c.dispatchSendAck(f.Payload)
			case TypeMsgDeliver:
				var d msgDeliver
				if err := decode(f.Payload, &d); err != nil {
					c.log().Warn("MSG_DELIVER 解析失败", "err", err)
					continue
				}
				select {
				case deliverCh <- d.Message:
				case <-done:
					return
				}
			case TypeSyncResp:
				var r syncResp
				if err := decode(f.Payload, &r); err != nil {
					c.log().Warn("SYNC_RESP 解析失败", "err", err)
					continue
				}
				select {
				case syncCh <- r:
				case <-done:
					return
				}
			case TypeSharePublishAck:
				c.dispatchSharePublish(f.Payload)
			case TypeShareIndexResp:
				c.dispatchShareIndex(f.Payload)
			case TypeShareRemoveAck:
				c.dispatchShareRemove(f.Payload)
			case TypeShareListResp:
				c.dispatchShareList(f.Payload)
			case TypeBlobInitAck:
				c.dispatchBlobInitAck(f.Payload)
			case TypeBlobFinishAck:
				c.dispatchBlobFinishAck(f.Payload)
			case TypeBlobReleaseAck:
				c.dispatchBlobReleaseAck(f.Payload)
			case TypeBlobUsageResp:
				c.dispatchBlobUsage(f.Payload)
			case TypeBlobGetHead:
				c.dispatchBlobGetHead(f.Payload)
			case TypeBlobData:
				c.dispatchBlobData(f.Payload)
			case TypeBlobGetEnd:
				c.dispatchBlobGetEnd(f.Payload)
			case TypeGroupMembersAck:
				c.dispatchGroupMembersAck(f.Payload)
			case TypeGroupSendAck:
				c.dispatchGroupSendAck(f.Payload)
			case TypeGroupMsg:
				sm, ok := c.handleGroupMsg(f.Payload)
				if !ok {
					continue
				}
				select {
				case deliverCh <- sm:
				case <-done:
					return
				}
			case TypePeerListResp:
				c.dispatchPeerListResp(f.Payload)
			case TypeRelayOpenAck:
				c.dispatchRelayOpenAck(f.Payload)
			case TypeRelayOpen:
				c.handleRelayOpen(f.Payload)
			case TypeRelayData:
				c.handleRelayData(f.Payload)
			case TypeRelayClose:
				c.handleRelayClose(f.Payload)
			}
			// 其余类型（HEARTBEAT_ACK / PRESENCE_ACK / BYE 之外的未知帧）
			// 一律忽略：服务端加新报文不能让老客户端断连。
		}
	}()
	// ctx 取消时只「吵醒」读循环（设读超时），不直接关连接：
	// 主循环还要发 BYE，提前 Close 会让服务端只看到 RST。
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.SetReadDeadline(time.Now())
		case <-done:
		}
	}()

	// 连接建立/重连后立刻补一次：离线期间攒下的消息不等下一个节拍。
	c.requestSync(conn)

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	syncTicker := time.NewTicker(syncInterval)
	defer syncTicker.Stop()

	n := 0
	for {
		select {
		case <-ctx.Done():
			c.sayBye(conn)
			return nil
		case err := <-errCh:
			// ctx 取消与读超时可能【同时】就绪（取消时正好设了一次读超时），
			// select 随机挑一个；此时报「i/o timeout」会把正常退出说成故障。
			if ctx.Err() != nil {
				c.sayBye(conn)
				return nil
			}
			return err
		case sm := <-deliverCh:
			c.applyDeliver(conn, sm)
		case r := <-syncCh:
			c.applySync(conn, r)
		case <-syncTicker.C:
			// 定期补拉：实时推送丢一条（服务端没推到、本机当时在忙）时，
			// 只有这个节拍能把消息追回来。
			c.requestSync(conn)
		case <-ticker.C:
			n++
			if err := c.write(conn, TypeHeartbeat, heartbeat{TS: time.Now().Unix()}); err != nil {
				return err
			}
			if n%3 == 0 {
				// 会话期重报不等待 ACK：读循环正在消费所有入站帧，
				// 在这里再读一次会把 ACK 抢走并永久阻塞。
				if err := c.sendPresence(conn, info); err != nil {
					return err
				}
			}
		}
	}
}

// sayBye 在退出前礼貌地下线：服务端据此立刻把会话标成离线，
// 而不是等到会话空闲超时才清理。
func (c *Client) sayBye(conn net.Conn) {
	_ = conn.SetWriteDeadline(time.Now().Add(500 * time.Millisecond))
	_ = c.write(conn, TypeBye, bye{Reason: "client shutdown"})
}

// reportPresence 是握手期的同步上报：必须等到 OK 才算「管理页可见」。
func (c *Client) reportPresence(conn net.Conn, info ports.PresenceInfo) error {
	if err := c.sendPresence(conn, info); err != nil {
		return err
	}
	var ack presenceAck
	if err := readJSON(conn, TypePresenceAck, &ack); err != nil {
		return err
	}
	if !ack.OK {
		// 策略拒绝（例如 allow_presence_only=false）重试也不会好：
		// 交给应用层走不可重试分支，并在设置页展示原因。
		return fmt.Errorf("%w: %s", ports.ErrServerPolicyRejected, ack.Reason)
	}
	return nil
}

// sendPresence 必须走 c.write：会话期它可能与 MSG_SEND 并发，
// 绕过写锁就会把两帧的字节交织在一起。
func (c *Client) sendPresence(conn net.Conn, info ports.PresenceInfo) error {
	return c.write(conn, TypePresenceReg, presenceReg{
		ClientID: info.ClientID,
		Nickname: info.Nickname,
		Version:  info.Version,
		OS:       info.OS,
		Caps:     info.Caps,
		Enhance:  true,
		TS:       time.Now().Unix(),
	})
}

func (c *Client) dial(ctx context.Context, addr string) (net.Conn, error) {
	timeout := c.DialTimeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	d := &net.Dialer{Timeout: timeout}
	if !c.TLS {
		return d.DialContext(ctx, "tcp", addr)
	}
	// 内网服务端多用自签证书：这里跳过链校验，身份以发现通告的指纹为准
	// （指纹会写入日志，便于管理员核对；与 §5.5 的信任列表方向一致）。
	return tls.DialWithDialer(d, "tcp", addr, &tls.Config{
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: true,
	})
}

// readJSON 读到目标帧为止；遇到 ERROR 帧立即转成可读错误。
func readJSON(conn net.Conn, want byte, v any) error {
	for {
		f, err := ReadFrame(conn)
		if err != nil {
			return err
		}
		switch f.Type {
		case want:
			return decode(f.Payload, v)
		case TypeError:
			var e errorPayload
			_ = decode(f.Payload, &e)
			return fmt.Errorf("swc: server error: %s", e.Message)
		case TypeBye:
			return errors.New("swc: server closed the session")
		}
	}
}
