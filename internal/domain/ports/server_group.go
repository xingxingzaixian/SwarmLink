package ports

import "context"

// ---------------------------------------------------------------------------
// 群消息广播与离线补齐（C-05）
// ---------------------------------------------------------------------------
//
// 与单聊（C-01）的差别：
//   - 单聊是「一对一托管」：服务端按 recipient 存一条，接收方上线后按游标取；
//   - 群是「一次提交、服务端按名册扇出」：发送方只发一条 GROUP_SEND，
//     在线成员实时推送，离线成员逐条落库后走同一个 SYNC 游标补齐。
//
// 因此客户端必须做两件事，缺一不可：
//  1. 群主把名册交给服务端（服务端只认群主，其他成员交不进去）；
//  2. 成员订阅该群，否则服务端不知道这条连接要不要收实时推送。
//
// 两者都失败时群聊仍然可用 —— P2P 扇出是默认路径，服务端只是
// 「跨网段 / 成员离线」时的补充路径。

// GroupRoster 是群主同步给服务端的名册快照。
type GroupRoster struct {
	GroupID string
	Name    string
	// Members 是当前 active 成员的节点 ID（含群主自己）。
	//
	// 必须是 active 而不是「名册里的所有人」：服务端会照单全收并按它扇出，
	// 带上已退出 / 已移出的人，等于把他们重新拉回群里收消息。
	Members []string
}

// GroupMembersResult 是名册同步结果。
type GroupMembersResult struct {
	OK          bool
	Reason      string
	MemberCount int
}

// GroupOutbound 是一条交给服务端广播的群消息。
//
// MsgID 与 P2P 那条完全一致：两条通道各送一份，接收端靠 msg_id 去重，
// 服务端也按 (recipient, msg_id) 幂等，因此重发不会产生重复消息。
type GroupOutbound struct {
	GroupID string
	MsgID   string
	Content string
	MsgType string
	FileID  string
	SentAt  int64 // 毫秒
}

// GroupSendResult 是服务端扇出统计。
type GroupSendResult struct {
	MsgID string
	OK    bool
	// Delivered / Stored 分别是「在线已推送」与「离线已托管」的人数。
	Delivered int
	Stored    int
	Reason    string
}

// GroupRelay 是群消息的服务端通道（C-05）。
//
// 实现契约：
//   - 未建立会话时立即返回错误，不允许阻塞等待重连（调用方有 P2P 与 outbox）；
//   - SetMembers 只有群主调用（服务端按连接身份判定，非群主会被拒）；
//   - Subscribe 必须容忍「服务端还没有这个群」：成员本地先有群、服务端名册
//     后到是常态（群主可能还没连过服务端），失败只能等下次再订阅，
//     不能因此把会话弄断 —— 断连会让重连后的订阅再失败一次，形成死循环。
type GroupRelay interface {
	Connected() bool
	SetMembers(ctx context.Context, r GroupRoster) (GroupMembersResult, error)
	Subscribe(ctx context.Context, groupID string) error
	Unsubscribe(ctx context.Context, groupID string) error
	SendGroup(ctx context.Context, m GroupOutbound) (GroupSendResult, error)
}
