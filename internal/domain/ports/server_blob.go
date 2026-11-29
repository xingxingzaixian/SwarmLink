package ports

import (
	"context"
	"io"
)

// 内容托管（C-03 上传 / C-04 回源下载）。
//
// 边界：托管是【显式、逐文件】的操作，默认全关。没有它，owner 离线时
// 只能看到目录（C-02）；有了它，接收方才能在 owner 离线时真正拿到文件。
//
// 传输走同一条服务端 TCP 连接：BLOB_CHUNK / BLOB_DATA 是裸字节帧
// （JSON 会把二进制放大 1.4 倍并破坏流式语义），因此写帧必须串行 ——
// 适配器内部用一把写锁保证，调用方不需要关心。

// BlobChunkSize 是上传播块大小。
//
// 1 MiB 的取舍：更小则帧头与调度开销占比上升，更大则单帧逼近 8 MiB 上限
// （超了连接会被直接断开），也不利于断点续传的粒度。
const BlobChunkSize = 1 << 20

// BlobInitRequest 是一次内容托管申请。
type BlobInitRequest struct {
	ShareID string
	Path    string
	Name    string
	// Hash 必须是小写 64 位 SHA-256；服务端会校验它与共享索引里的一致。
	Hash string
	Size int64
}

// 服务端受理状态。
const (
	// BlobStatusNeed 表示需要（继续）上传。
	BlobStatusNeed = "need"
	// BlobStatusExists 表示内容已在服务端（秒传 / 同一路径已托管）。
	BlobStatusExists = "exists"
	// BlobStatusQuota 表示超出配额（与服务端字符串保持一致，别写成 "quota"）。
	BlobStatusQuota = "quota_exceeded"
	// BlobStatusRejected 表示被拒绝（许可、索引不一致等）。
	BlobStatusRejected = "rejected"
)

// BlobInitResult 是申请结果。
type BlobInitResult struct {
	Status string
	RefID  string
	Hash   string
	Size   int64
	// Uploaded 是服务端已收到的字节数：从它之后续传，而不是从 0 重来。
	Uploaded int64
	Used     int64
	Quota    int64
	Reason   string
}

// BlobFinishResult 是完成校验的结果。
type BlobFinishResult struct {
	OK     bool
	RefID  string
	Size   int64
	Used   int64
	Quota  int64
	Reason string
}

// BlobUsage 是当前身份的内容托管用量。
//
// 服务端的单文件上限不在 BLOB_USAGE_RESP 里（协议没有这个字段），
// 超过上限只能在 INIT 时被拒（BlobStatusRejected + 可读原因），
// 所以客户端不做本地预判 —— 猜一个上限比直接问更糟。
type BlobUsage struct {
	Used      int64
	Quota     int64
	RefCount  int
	BlobCount int
}

// BlobHead 是托管内容的元信息。
type BlobHead struct {
	Hash string
	Name string
	Size int64
}

// BlobReader 是托管内容的顺序读取流。
//
// 必须是流式：一个 2GB 的文件不可能整体读进内存再交付，Read 返回
// io.EOF 才算完整读完（此时调用方才能提交落盘）。
type BlobReader interface {
	io.Reader
	Head() BlobHead
	// Close 提前终止读取；未读完就 Close 时调用方必须丢弃半截文件。
	Close() error
}

// BlobHost 是内容托管通道。
type BlobHost interface {
	Connected() bool
	// Init 申请托管；Status=exists 时可跳过上传。
	Init(ctx context.Context, req BlobInitRequest) (BlobInitResult, error)
	// AppendChunk 追加一块数据（无逐块应答，失败只能由 Finish 发现）。
	AppendChunk(ctx context.Context, data []byte) error
	// Finish 提交并校验哈希。
	Finish(ctx context.Context, hash, refID string) (BlobFinishResult, error)
	// Release 删除一条托管引用（回收配额）。
	Release(ctx context.Context, refID string) error
	// Usage 查询当前身份的配额用量。
	Usage(ctx context.Context) (BlobUsage, error)
	// Open 按内容哈希打开托管内容（owner 离线时下载的唯一来源）。
	Open(ctx context.Context, hash string) (BlobReader, error)
}
