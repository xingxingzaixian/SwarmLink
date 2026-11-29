package ports

import "context"

// ---------------------------------------------------------------------------
// 服务端离线消息（C-01）
// ---------------------------------------------------------------------------
//
// 这一组端口只描述「服务端能不能替我收着消息」这件事，不包含任何 SWC 报文
// 细节（类型号、JSON 字段名、帧头）：协议细节留在 internal/adapters/net/swc，
// 应用层只认识下面这些结构。
//
// 与 P2P 的关系：服务端托管是【兜底】，不是主路径。P2P 通则不碰服务端；
// 只有 P2P 建连失败或对端离线时，才把同一条 msg_id 的消息交给服务端。

// ServerMessage 是一条经服务端托管/中转的单聊消息。
//
// Seq 由服务端分配，同时充当增量同步游标；客户端不生成、只回传。
type ServerMessage struct {
	Seq         int64
	MsgID       string
	ConvID      string
	SenderID    string
	RecipientID string
	// GroupID 非空表示群消息。M1 只实现单聊，收到群消息时由应用层跳过
	// （游标仍要推进，否则会卡在同一条群消息上反复拉取）。
	GroupID   string
	Content   string
	MsgType   string
	FileID    string
	SentAt    int64 // 毫秒
	RecvAt    int64 // 毫秒（服务端托管时间，0 表示未知）
	Delivered bool
}

// ServerSendResult 是服务端对一条托管消息的应答。
type ServerSendResult struct {
	MsgID string
	OK    bool
	Seq   int64
	// Stored 表示服务端已落库：接收方之后任意时刻上线都能按游标补齐。
	Stored bool
	// Delivered 表示接收方此刻在线、服务端已实时推送成功。
	Delivered bool
	Reason    string
}

// OfflineMessenger 是「把消息交给服务端托管」的出口（C-01）。
//
// 实现契约：
//   - 未建立会话时立即返回错误（调用方据此回退到 outbox），不允许阻塞等待重连；
//   - 必须受 ctx 约束：服务端不回应答时不能把发送协程永久挂住；
//   - 同一个 msg_id 重复提交必须由服务端按幂等处理（客户端不做去重）。
type OfflineMessenger interface {
	SendOffline(ctx context.Context, m ServerMessage) (ServerSendResult, error)
	// Connected 报告当前是否有可用会话（应用层据此决定是否值得尝试）。
	Connected() bool
}

// ServerCursorStore 持久化「本机已同步到服务端哪一条」。
//
// 只有一条游标（本机身份在服务端上的收件位置），不需要 key：
// 多开几个 key 反而会让「换身份后游标串味」成为可能。
//
// 语义要求（两个存储实现必须一致）：
//   - ServerCursor 从未写入过时返回 0，不返回错误；
//   - SetServerCursor 只前进不后退：乱序的重连或重复 ACK 不得把游标拉回去，
//     否则会出现「已经收过的消息又被拉一遍」。
type ServerCursorStore interface {
	ServerCursor() (int64, error)
	SetServerCursor(cursor int64) error
}
