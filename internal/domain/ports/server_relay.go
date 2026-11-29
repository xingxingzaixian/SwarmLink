package ports

import "context"

// ---------------------------------------------------------------------------
// 兜底中继（C-06）与服务端目录（C-09）
// ---------------------------------------------------------------------------

// 中继事件的种类。
const (
	// RelayEventOpen：服务端把一条中继推给了本机（接收侧入口）。
	RelayEventOpen = "open"
	// RelayEventData：中继数据（载荷是两端约定的内层内容）。
	RelayEventData = "data"
	// RelayEventClose：中继被关闭（对方完成、放弃或服务端断开）。
	RelayEventClose = "close"
)

// RelayEvent 是服务端推来的中继事件。
//
// 中继是「实时转发」而不是托管：接收方必须在线，服务端只做转发。
// 因此它解决的是「两端都在线但直连不通」，而不是「对方离线」。
type RelayEvent struct {
	Kind       string
	TransferID string
	// From 是对端的 client_id（客户端上报时用的是节点 ID 字符串）。
	From     string
	FileName string
	FileSize int64
	// Data 是 RELAY_DATA 的载荷（不含 transfer_id 前缀）。
	Data []byte
	// Reason 是关闭原因（对方给的文案，可直接展示）。
	Reason string
}

// RelayOpenRequest 是申请一条中继的请求。
type RelayOpenRequest struct {
	// TransferID 是本次传输的标识，两端用它对齐（用任务 id 最省事）。
	TransferID string
	// To 是接收方的 client_id。
	To       string
	FileName string
	FileSize int64
}

// RelayOpenResult 是服务端对中继申请的受理结果。
type RelayOpenResult struct {
	OK     bool
	Reason string
}

// RelayPort 是兜底中继通道。
//
// 语义约束：
//   - OpenRelay 只表示「服务端受理并已通知对方」，不表示对方已经收下
//     （协议没有回执）；对方拒绝时它会发一条 RELAY_CLOSE。
//   - 未连接时立刻返回错误：调用方本来就有 P2P 与等待重试两条路，
//     卡在这里只会让发送协程排队。
type RelayPort interface {
	Connected() bool
	OpenRelay(ctx context.Context, req RelayOpenRequest) (RelayOpenResult, error)
	SendRelayData(ctx context.Context, transferID string, data []byte) error
	CloseRelay(ctx context.Context, transferID, reason string) error
}

// PeerLister 是服务端目录查询。
//
// 只提供「发起请求」：响应由适配器直接交给注册的回调，
// 因为目录是「连上就有」的附带信息，不该让调用方拿着 ctx 等它。
type PeerLister interface {
	RequestPeerList(ctx context.Context) error
}
