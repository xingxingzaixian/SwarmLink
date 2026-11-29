package ports

import "context"

// 共享索引托管（C-02 / L-A）：把共享的【目录元数据】托管到服务端，
// 让 owner 离线时别人仍能看到共享并浏览清单。
//
// 边界（务必与 C-03 区分开）：
//   - 这里只搬「有哪些文件、多大」这类元数据，一个字节的文件内容都不上传；
//   - 真正的下载仍然依赖 owner 在线（P2P），内容托管是 M3（C-03/C-04）的事。
//
// 可见性与服务端的关系：服务端只认 all / private 两档，且 private 只有
// owner 自己能看（它不可能知道谁在群组里、谁在白名单里）。因此「指定人 /
// 仅群组」的共享托管后，别人拿不到索引 —— 这是安全方向上的取舍，
// 不是缺陷。客户端在展示时仍要按本地已知的可见性再判一次（见 ShareApp）。
type ServerShareHost interface {
	// Connected 报告托管通道是否可用（服务端会话已建立）。
	Connected() bool

	// PublishShare 全量替换一条共享的索引。
	//
	// 全量而不是增量：服务端 replace=false 只是「按路径覆盖」，删除掉的
	// 文件永远不会消失；客户端每次都拿得出完整清单，直接用 replace 才能
	// 让「刷新索引删掉已不存在的文件」真正生效。
	PublishShare(ctx context.Context, shareID, name, visibility string, items []ServerShareItem) (ServerSharePublishResult, error)

	// RemoveShare 取消托管。
	RemoveShare(ctx context.Context, shareID string) error

	// ListShares 拉取托管清单；owner 为空表示「我能看到的全部」。
	ListShares(ctx context.Context, owner string) ([]ServerShareSummary, error)

	// ShareItems 分页拉取某条共享的索引。
	//
	// 必须分页：一个共享可能有上万条，一次性下发既撑爆单帧上限，
	// 也让「只看第一页」的场景付出全部带宽。
	ShareItems(ctx context.Context, shareID string, offset, limit int) (ServerSharePage, error)
}

// ServerShareItem 是托管索引里的一条目录项。
type ServerShareItem struct {
	Path  string
	Name  string
	Size  int64
	Hash  string
	MTime int64
	// IsDir 表示空目录占位项 —— 丢了它，托管索引里的空目录会凭空消失。
	IsDir bool
}

// ServerShareSummary 是一条托管共享的元数据。
type ServerShareSummary struct {
	ShareID string
	OwnerID string
	Name    string
	// Visibility 是服务端的取值：all / private / org。
	// 它是【服务端的判断】，客户端展示前还要按本地已知信息再判一次。
	Visibility  string
	ItemCount   int
	TotalSize   int64
	UpdatedAt   int64
	OwnerOnline bool
}

// ServerSharePage 是一页索引。
type ServerSharePage struct {
	Share ServerShareSummary
	Items []ServerShareItem
	// Offset 是本页起点，Total 是总条目数（用于判断要不要继续翻页）。
	Offset int
	Total  int
}

// ServerSharePublishResult 是发布受理结果。
type ServerSharePublishResult struct {
	OK bool
	// Reason 是服务端给的拒绝原因，必须原样展示给用户：
	// 「已达信息托管条目上限」这类提示照抄日志没有任何意义。
	Reason    string
	ItemCount int
	TotalSize int64
}
