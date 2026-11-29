package swc

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// ---------------------------------------------------------------------------
// UDP 发现（SWAN）
// ---------------------------------------------------------------------------

var udpMagic = [4]byte{'S', 'W', 'A', 'N'}

const (
	udpVersion      byte = 0x01
	udpPrefixLen         = 6
	udpTypeDiscover byte = 0x01
	udpTypeAnnounce byte = 0x02
)

// discover 是探测报文。
type discover struct {
	ClientID string   `json:"client_id"`
	Version  string   `json:"version"`
	WantCaps []string `json:"want_caps,omitempty"`
}

// announce 是服务端通告。只保留客户端需要的字段，服务端新增字段会被忽略。
type announce struct {
	ServerID      string   `json:"server_id"`
	Name          string   `json:"name"`
	IP            string   `json:"ip,omitempty"`
	TCPPort       int      `json:"port"`
	Edition       string   `json:"edition"`
	Capabilities  []string `json:"capabilities"`
	RequiresAuth  bool     `json:"requires_auth"`
	Fingerprint   string   `json:"fingerprint"`
	ProtoVersion  int      `json:"proto_version"`
	TS            int64    `json:"ts"`
	LicenseValid  bool     `json:"license_valid"`
	LicenseExpiry int64    `json:"license_expiry,omitempty"`
	PublicKey     string   `json:"public_key"`
	Sig           string   `json:"sig"`
}

// signingBytes 必须与服务端的字段顺序逐字一致（空格也是签名的一部分）。
func (a announce) signingBytes() []byte {
	return []byte(strings.Join([]string{
		a.ServerID, a.Name, a.IP, strconv.Itoa(a.TCPPort), a.Edition,
		strings.Join(a.Capabilities, ","), strconv.FormatBool(a.RequiresAuth),
		a.Fingerprint, strconv.Itoa(a.ProtoVersion), strconv.FormatInt(a.TS, 10),
	}, "\n"))
}

// verify 校验通告签名；校验不过一律当作「不是可信服务端」。
func (a announce) verify() bool {
	pub, err := base64.StdEncoding.DecodeString(a.PublicKey)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return false
	}
	sig, err := base64.StdEncoding.DecodeString(a.Sig)
	if err != nil {
		return false
	}
	return ed25519.Verify(ed25519.PublicKey(pub), a.signingBytes(), sig)
}

func encodeUDP(typ byte, v any) ([]byte, error) {
	body, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	buf := make([]byte, 0, udpPrefixLen+len(body))
	buf = append(buf, udpMagic[:]...)
	buf = append(buf, udpVersion, typ)
	buf = append(buf, body...)
	return buf, nil
}

func decodeUDP(b []byte) (byte, []byte, error) {
	if len(b) < udpPrefixLen {
		return 0, nil, ErrBadFrame
	}
	if b[0] != udpMagic[0] || b[1] != udpMagic[1] || b[2] != udpMagic[2] || b[3] != udpMagic[3] {
		return 0, nil, ErrBadFrame
	}
	return b[5], b[udpPrefixLen:], nil
}

// ---------------------------------------------------------------------------
// TCP 控制报文
// ---------------------------------------------------------------------------

type hello struct {
	ProtoVersion  int      `json:"proto_version"`
	ClientID      string   `json:"client_id"`
	ClientVersion string   `json:"client_version"`
	Nickname      string   `json:"nickname"`
	OS            string   `json:"os"`
	Caps          []string `json:"caps"`
	Enhance       bool     `json:"enhance"`
	AuthToken     string   `json:"auth_token,omitempty"`
	AuthMode      string   `json:"auth_mode,omitempty"`
}

type helloAck struct {
	ServerID     string         `json:"server_id"`
	ServerName   string         `json:"server_name"`
	ProtoVersion int            `json:"proto_version"`
	RequiresAuth bool           `json:"requires_auth"`
	Fingerprint  string         `json:"fingerprint"`
	Edition      string         `json:"edition"`
	Policy       *serverPolicy  `json:"policy,omitempty"`
	License      *serverLicense `json:"license,omitempty"`
}

type presenceReg struct {
	ClientID string   `json:"client_id"`
	Nickname string   `json:"nickname"`
	IP       string   `json:"ip,omitempty"`
	Version  string   `json:"version"`
	OS       string   `json:"os"`
	Caps     []string `json:"caps"`
	Enhance  bool     `json:"enhance"`
	TS       int64    `json:"ts"`
}

type presenceAck struct {
	OK         bool   `json:"ok"`
	Reason     string `json:"reason,omitempty"`
	ServerTime int64  `json:"server_time"`
}

type authReq struct {
	Mode     string `json:"mode"`
	Token    string `json:"token,omitempty"`
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
	ClientID string `json:"client_id"`
}

type authAck struct {
	OK     bool   `json:"ok"`
	Reason string `json:"reason,omitempty"`
	UserID string `json:"user_id,omitempty"`
	OrgID  string `json:"org_id,omitempty"`
	Role   string `json:"role,omitempty"`
	// Policy / License 是 AUTH_ACK 下发的完整快照（HELLO_ACK 那份可能更简）。
	Policy  *serverPolicy  `json:"policy,omitempty"`
	License *serverLicense `json:"license,omitempty"`
}

type heartbeat struct {
	TS int64 `json:"ts"`
}

type heartbeatAck struct {
	TS            int64 `json:"ts"`
	ServerTime    int64 `json:"server_time"`
	Concurrent    int   `json:"concurrent"`
	MaxConcurrent int   `json:"max_concurrent"`
}

type errorPayload struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type bye struct {
	Reason string `json:"reason,omitempty"`
}

// ---------------------------------------------------------------------------
// 离线消息（C-01，类型号与服务端 internal/protocol/wire.go 一致）
// ---------------------------------------------------------------------------

// msgSend 投递一条单聊消息；接收方离线时由服务端托管。
//
// ConvID 必须是对称的 DirectConvID：服务端只透传，接收端会按 sender_id
// 自己再算一遍，两端算不一致就会出现「各存半条会话」。
type msgSend struct {
	To      string `json:"to"`
	MsgID   string `json:"msg_id"`
	ConvID  string `json:"conv_id"`
	Content string `json:"content"`
	MsgType string `json:"msg_type"`
	FileID  string `json:"file_id,omitempty"`
	SentAt  int64  `json:"sent_at"`
}

type msgSendAck struct {
	MsgID     string `json:"msg_id"`
	OK        bool   `json:"ok"`
	Seq       int64  `json:"seq,omitempty"`
	Stored    bool   `json:"stored"`
	Delivered bool   `json:"delivered"`
	Reason    string `json:"reason,omitempty"`
}

// serverMessage 是服务端托管消息的线上形态（对应服务端 model.Message）。
// 字段名逐个对齐，多出来的字段（group_id / created_at / delivered）必须保留，
// 否则群消息与「服务端已投递」的判定会静默丢失。
type serverMessage struct {
	Seq         int64  `json:"seq"`
	MsgID       string `json:"msg_id"`
	ConvID      string `json:"conv_id"`
	SenderID    string `json:"sender_id"`
	RecipientID string `json:"recipient_id"`
	GroupID     string `json:"group_id,omitempty"`
	Content     string `json:"content"`
	MsgType     string `json:"msg_type"`
	FileID      string `json:"file_id,omitempty"`
	SentAt      int64  `json:"sent_at"`
	CreatedAt   int64  `json:"created_at"`
	Delivered   bool   `json:"delivered"`
}

type msgDeliver struct {
	Message serverMessage `json:"message"`
}

type syncReq struct {
	// Cursor 是「已经确认收到哪一条」：服务端据此标记投递并返回更大的 seq。
	Cursor int64 `json:"cursor"`
	Limit  int   `json:"limit,omitempty"`
}

// syncResp 只保留 M1 用得到的字段；shares/peers/policy 留给 C-02/C-07，
// 这里不解析也不拒绝（未知字段一律忽略，服务端加字段不会打破兼容）。
type syncResp struct {
	Messages   []serverMessage `json:"messages"`
	NextCursor int64           `json:"next_cursor"`
	HasMore    bool            `json:"has_more"`
	ServerTime int64           `json:"server_time"`
	// 策略会在每次同步时重新下发：管理员改完策略，客户端最迟在一个同步
	// 节拍内生效，不需要重连。
	Policy  *serverPolicy  `json:"policy,omitempty"`
	License *serverLicense `json:"license,omitempty"`
}

type msgAck struct {
	Cursor int64 `json:"cursor"`
}

// ---------------------------------------------------------------------------
// 共享索引托管（C-02）
// ---------------------------------------------------------------------------

type shareItem struct {
	Path  string `json:"path"`
	Name  string `json:"name"`
	Size  int64  `json:"size"`
	Hash  string `json:"hash,omitempty"`
	MTime int64  `json:"mtime,omitempty"`
	IsDir bool   `json:"is_dir,omitempty"`
}

type sharePublish struct {
	ShareID    string      `json:"share_id"`
	Name       string      `json:"name"`
	Owner      string      `json:"owner,omitempty"`
	Visibility string      `json:"visibility"`
	Replace    bool        `json:"replace"`
	Items      []shareItem `json:"items"`
}

type sharePublishAck struct {
	OK        bool   `json:"ok"`
	Reason    string `json:"reason,omitempty"`
	ShareID   string `json:"share_id"`
	ItemCount int    `json:"item_count"`
	TotalSize int64  `json:"total_size"`
}

type shareIndexReq struct {
	ShareID string `json:"share_id"`
	Offset  int    `json:"offset"`
	Limit   int    `json:"limit,omitempty"`
}

// serverShare 对应服务端 model.Share；OwnerOnline 让客户端知道
// 「这条的 owner 此刻是否真的能 P2P 下载」。
type serverShare struct {
	ShareID     string `json:"share_id"`
	OwnerID     string `json:"owner_id"`
	Name        string `json:"name"`
	Visibility  string `json:"visibility"`
	ItemCount   int    `json:"item_count"`
	TotalSize   int64  `json:"total_size"`
	UpdatedAt   int64  `json:"updated_at"`
	OwnerOnline bool   `json:"owner_online"`
}

// shareIndexResp 的拒绝原因字段是 reason（P2P 版叫 error）：
// 两个协议同名不同形，这里以服务端为准。
type shareIndexResp struct {
	OK      bool        `json:"ok"`
	Reason  string      `json:"reason,omitempty"`
	ShareID string      `json:"share_id"`
	Share   serverShare `json:"share"`
	Items   []shareItem `json:"items"`
	Offset  int         `json:"offset"`
	Total   int         `json:"total"`
}

type shareRemove struct {
	ShareID string `json:"share_id"`
}

type shareRemoveAck struct {
	OK     bool   `json:"ok"`
	Reason string `json:"reason,omitempty"`
}

type shareListReq struct {
	Owner string `json:"owner,omitempty"`
}

type shareListResp struct {
	Shares []serverShare `json:"shares"`
}

// ---------------------------------------------------------------------------
// 内容托管（C-03 / C-04）
// ---------------------------------------------------------------------------

type blobInit struct {
	Hash    string `json:"hash"`
	Size    int64  `json:"size"`
	ShareID string `json:"share_id"`
	Path    string `json:"path"`
	Name    string `json:"name"`
}

// blobInitAck 的 status 取值：need / exists / quota_exceeded / rejected。
type blobInitAck struct {
	Status   string `json:"status"`
	Reason   string `json:"reason,omitempty"`
	RefID    string `json:"ref_id,omitempty"`
	Hash     string `json:"hash"`
	Size     int64  `json:"size"`
	Used     int64  `json:"used"`
	Quota    int64  `json:"quota"`
	Uploaded int64  `json:"uploaded,omitempty"`
}

type blobFinish struct {
	Hash  string `json:"hash"`
	RefID string `json:"ref_id"`
}

type blobFinishAck struct {
	OK     bool   `json:"ok"`
	Reason string `json:"reason,omitempty"`
	RefID  string `json:"ref_id"`
	Dedup  bool   `json:"dedup"`
	Used   int64  `json:"used"`
	Quota  int64  `json:"quota"`
}

type blobRelease struct {
	RefID string `json:"ref_id"`
}

type blobReleaseAck struct {
	OK     bool   `json:"ok"`
	Reason string `json:"reason,omitempty"`
	Used   int64  `json:"used"`
	Quota  int64  `json:"quota"`
}

type blobUsageResp struct {
	Used      int64 `json:"used"`
	Quota     int64 `json:"quota"`
	RefCount  int   `json:"ref_count"`
	BlobCount int   `json:"blob_count"`
}

type blobGet struct {
	RefID string `json:"ref_id,omitempty"`
	Hash  string `json:"hash,omitempty"`
}

type blobGetHead struct {
	OK        bool   `json:"ok"`
	Reason    string `json:"reason,omitempty"`
	RefID     string `json:"ref_id,omitempty"`
	Hash      string `json:"hash,omitempty"`
	Size      int64  `json:"size,omitempty"`
	Name      string `json:"name,omitempty"`
	ChunkSize int    `json:"chunk_size,omitempty"`
}

type blobGetEnd struct {
	RefID string `json:"ref_id"`
	Bytes int64  `json:"bytes"`
}

// ---------------------------------------------------------------------------
// 群消息广播（C-05）
// ---------------------------------------------------------------------------

// groupMembersSet 同步群名册。服务端只接受群主提交（按连接身份判定）。
type groupMembersSet struct {
	GroupID string   `json:"group_id"`
	Name    string   `json:"name"`
	Members []string `json:"members"`
}

type groupMembersAck struct {
	OK          bool   `json:"ok"`
	Reason      string `json:"reason,omitempty"`
	GroupID     string `json:"group_id"`
	MemberCount int    `json:"member_count"`
}

type groupSub struct {
	GroupID string `json:"group_id"`
}

type groupUnsub struct {
	GroupID string `json:"group_id"`
}

// groupSend 由发送方交给服务端广播；服务端为离线成员逐条托管。
type groupSend struct {
	GroupID string `json:"group_id"`
	MsgID   string `json:"msg_id"`
	Content string `json:"content"`
	MsgType string `json:"msg_type"`
	FileID  string `json:"file_id,omitempty"`
	SentAt  int64  `json:"sent_at"`
}

type groupSendAck struct {
	MsgID     string `json:"msg_id"`
	OK        bool   `json:"ok"`
	Reason    string `json:"reason,omitempty"`
	Delivered int    `json:"delivered"`
	Stored    int    `json:"stored"`
}

// groupMsg 是服务端推给群成员的实时消息。
//
// 线上没有 conv_id：群消息的会话 ID 就是 group_id，转成 ports.ServerMessage
// 时由适配器补上（应用层不该为「两条来路」写两套会话推导）。
type groupMsg struct {
	GroupID  string `json:"group_id"`
	MsgID    string `json:"msg_id"`
	SenderID string `json:"sender_id"`
	Content  string `json:"content"`
	MsgType  string `json:"msg_type"`
	FileID   string `json:"file_id,omitempty"`
	SentAt   int64  `json:"sent_at"`
	Seq      int64  `json:"seq,omitempty"`
}

// ---------------------------------------------------------------------------
// 服务端目录（C-09）与兜底中继（C-06）
// ---------------------------------------------------------------------------

// peerListReq 请求服务端目录。服务端无条件返回全量（它忽略增量参数）。
type peerListReq struct{}

// peerListEntry 与服务端的目录条目同构。
type peerListEntry struct {
	ClientID string `json:"client_id"`
	Nickname string `json:"nickname"`
	Addr     string `json:"addr"`
	Version  string `json:"version"`
	Enhanced bool   `json:"enhanced"`
	LastSeen int64  `json:"last_seen"`
}

type peerListResp struct {
	Peers []peerListEntry `json:"peers"`
}

// relayOpen 申请一条兜底中继（发送方 → 服务端）。
type relayOpen struct {
	TransferID string `json:"transfer_id"`
	To         string `json:"to"`
	FileName   string `json:"file_name"`
	FileSize   int64  `json:"file_size"`
}

// relayOpenAck 是服务端的受理结果。
type relayOpenAck struct {
	TransferID string `json:"transfer_id"`
	OK         bool   `json:"ok"`
	Reason     string `json:"reason,omitempty"`
}

// relayClose 关闭中继（双向）。
type relayClose struct {
	TransferID string `json:"transfer_id"`
	Reason     string `json:"reason,omitempty"`
}

// RELAY_DATA 是裸字节载荷：[2B idLen][transfer_id][data]。
// 服务端原样转发，不解析内容 —— 因此内层放什么由两端自己约定。
// 注意 transfer_id 的长度上限是 128 字节（服务端按这个上限校验）。

func encode(v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("swc: encode: %w", err)
	}
	return b, nil
}

func decode(b []byte, v any) error {
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("swc: decode: %w", err)
	}
	return nil
}
