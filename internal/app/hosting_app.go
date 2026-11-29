package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sync"

	"github.com/swarmlink/swarmlink/internal/domain/ports"
	"github.com/swarmlink/swarmlink/internal/domain/share"
)

// HostingApp 把共享里的【单个文件】托管到服务端（C-03）。
//
// 为什么逐文件而不是整个共享：
//   - 托管消耗的是服务端配额与上行带宽，用户需要能精确选择哪些文件值得；
//   - 清单（C-02）始终是全量的，「能看哪些」与「能下哪些」是两个决定。
//
// 为什么哈希在这里算而不是扫描共享时算：
//
//	扫描发生在每个目录的刷新周期里，对一个大目录全量读一遍会把「刷新索引」
//	变成分钟级操作；而托管是用户显式的一次动作，等得值。
type HostingApp struct {
	shares *ShareApp
	clk    ports.Clock
	bus    ports.EventBus
	lg     *slog.Logger

	// 与 ShareApp.Server 同样的理由：组合根在 Start 之后注入，
	// 而 wails 调用可能并发读 —— 裸字段就是数据竞争。
	blobMu sync.RWMutex
	blobs  ports.BlobHost

	// ServerPolicy 返回服务端下发的策略（C-07），nil 表示未接入增强服务端。
	//
	// 用它执行 content_quota_bytes 的本地预检：配额不足时连哈希都不该算
	// （几个 GB 的文件读一遍就是分钟级），直接给出「还差多少」的提示。
	ServerPolicy ports.ServerPolicySource
}

// NewHostingApp 构造托管服务。
func NewHostingApp(shares *ShareApp, clk ports.Clock, bus ports.EventBus, lg *slog.Logger) *HostingApp {
	return &HostingApp{shares: shares, clk: clk, bus: bus, lg: lg}
}

// SetBlobHost 注入内容托管通道（组合根调用）。
func (a *HostingApp) SetBlobHost(h ports.BlobHost) {
	a.blobMu.Lock()
	a.blobs = h
	a.blobMu.Unlock()
}

func (a *HostingApp) blobHost() ports.BlobHost {
	a.blobMu.RLock()
	defer a.blobMu.RUnlock()
	return a.blobs
}

// HostResult 是一次托管的受理结果。
type HostResult struct {
	ShareID string
	Path    string
	Hash    string
	Size    int64
	// Dedup 表示服务端已有这份内容（秒传），没有真正上传字节。
	Dedup bool
}

// HostFile 把一个文件的内容托管到服务端。
//
// 同步执行：调用方（wails）本来就在独立 goroutine 里，前端只看到按钮
// 进入 loading。上传过程没有细粒度进度条，但结束/失败的结论一定回到调用方，
// 不会出现「点了没反应」。
func (a *HostingApp) HostFile(ctx context.Context, shareID, relPath string) (HostResult, error) {
	host := a.blobHost()
	if host == nil {
		return HostResult{}, errors.New("hosting: 未接入服务端内容托管")
	}
	if !host.Connected() {
		return HostResult{}, errors.New("hosting: 服务端未连接，请稍后再试")
	}

	sh, item, abs, err := a.locate(shareID, relPath)
	if err != nil {
		return HostResult{}, err
	}

	// 配额预检放在算哈希之前：大文件读一遍是分钟级，而配额不足
	// 无论内容是什么都一定会被拒。已托管的路径跳过（重复托管是秒传，不占新配额）。
	if item.Hash == "" {
		if err := a.checkQuota(ctx, host, abs); err != nil {
			return HostResult{}, err
		}
	}

	// 以磁盘上的真实大小为准：索引里的 size 可能是上次扫描的快照，
	// 而上报错误的 size 会让服务端把上传判成「超出声明大小」。
	hash, size, err := hashFile(ctx, abs)
	if err != nil {
		return HostResult{}, fmt.Errorf("hosting: 计算文件校验值失败: %w", err)
	}

	init, err := host.Init(ctx, ports.BlobInitRequest{
		ShareID: sh.ID, Path: item.Path, Name: item.Name, Hash: hash, Size: size,
	})
	if err != nil {
		return HostResult{}, fmt.Errorf("hosting: 申请托管失败: %w", err)
	}

	dedup := false
	switch init.Status {
	case ports.BlobStatusExists:
		// 秒传或同一路径已托管：内容已在服务端，不需要再传。
		dedup = true
	case ports.BlobStatusNeed:
		if err := a.uploadFile(ctx, host, abs, size, init.Uploaded); err != nil {
			return HostResult{}, err
		}
		fin, err := host.Finish(ctx, hash, init.RefID)
		if err != nil {
			return HostResult{}, fmt.Errorf("hosting: 提交托管失败: %w", err)
		}
		if !fin.OK {
			return HostResult{}, fmt.Errorf("hosting: %s", fallbackText(init.Reason, "服务端校验失败"))
		}
	case ports.BlobStatusQuota:
		return HostResult{}, fmt.Errorf("hosting: %s", fallbackText(init.Reason, "已超出内容托管配额，请先取消部分已托管文件"))
	default:
		return HostResult{}, fmt.Errorf("hosting: %s", fallbackText(init.Reason, "服务端拒绝了托管请求"))
	}

	// 回填哈希：别人要从清单里拿到 hash 才能回源下载（BLOB_GET 只认 hash）。
	if err := a.shares.MarkHosted(sh.ID, item.Path, hash, size); err != nil {
		return HostResult{}, fmt.Errorf("hosting: 内容已托管，但更新本地索引失败: %w", err)
	}
	if a.lg != nil {
		a.lg.Info("hosting: 文件已托管", "share_id", sh.ID, "path", item.Path,
			"size", size, "dedup", dedup)
	}
	return HostResult{ShareID: sh.ID, Path: item.Path, Hash: hash, Size: size, Dedup: dedup}, nil
}

// UnhostFile 取消托管并释放配额。
func (a *HostingApp) UnhostFile(ctx context.Context, shareID, relPath string) error {
	host := a.blobHost()
	if host == nil {
		return errors.New("hosting: 未接入服务端内容托管")
	}
	sh, item, _, err := a.locate(shareID, relPath)
	if err != nil {
		return err
	}
	if item.Hash == "" {
		return nil // 本来就没托管
	}

	// 服务端的 RELEASE 只认 ref_id，而 ref_id 只在 INIT/FINISH 应答里出现。
	// 对已托管的路径再 INIT 一次是幂等的（返回 exists + 原 ref_id），
	// 用这个方式换回 ref_id 比在本地另存一张引用表可靠得多。
	init, err := host.Init(ctx, ports.BlobInitRequest{
		ShareID: sh.ID, Path: item.Path, Name: item.Name, Hash: item.Hash, Size: item.Size,
	})
	if err != nil {
		return fmt.Errorf("hosting: 查询托管引用失败: %w", err)
	}
	if init.Status == ports.BlobStatusExists && init.RefID != "" {
		if err := host.Release(ctx, init.RefID); err != nil {
			return fmt.Errorf("hosting: 释放托管内容失败: %w", err)
		}
	}
	if err := a.shares.ClearHosted(sh.ID, item.Path); err != nil {
		return err
	}
	if a.lg != nil {
		a.lg.Info("hosting: 已取消托管", "share_id", sh.ID, "path", item.Path)
	}
	return nil
}

// Usage 查询当前身份的配额用量。
func (a *HostingApp) Usage(ctx context.Context) (ports.BlobUsage, error) {
	host := a.blobHost()
	if host == nil {
		return ports.BlobUsage{}, errors.New("hosting: 未接入服务端内容托管")
	}
	return host.Usage(ctx)
}

// checkQuota 在算哈希与上传之前做一次本地配额预检。
//
// 只是预检，不是判据：真正的拒绝仍由服务端 BLOB_INIT 的 quota_exceeded 给出。
// 查不到用量（服务端刚好断线 / 旧服务端不支持）时直接放行 ——
// 本地预检不该变成一个新的失败点。
func (a *HostingApp) checkQuota(ctx context.Context, host ports.BlobHost, abs string) error {
	if a.ServerPolicy == nil {
		return nil
	}
	pol, ok := a.ServerPolicy()
	if !ok || pol.ContentQuotaBytes <= 0 {
		return nil
	}
	st, err := os.Stat(abs)
	if err != nil {
		return fmt.Errorf("hosting: 读取文件大小失败: %w", err)
	}
	usage, err := host.Usage(ctx)
	if err != nil {
		if a.lg != nil {
			a.lg.Debug("hosting: 查询托管用量失败，跳过本地配额预检", "err", err)
		}
		return nil
	}
	remain := pol.ContentQuotaBytes - usage.Used
	if remain < 0 {
		remain = 0
	}
	if st.Size() > remain {
		return fmt.Errorf("hosting: 文件大小 %s 超过剩余托管配额 %s（上限 %s，已用 %s）",
			formatBytes(st.Size()), formatBytes(remain),
			formatBytes(pol.ContentQuotaBytes), formatBytes(usage.Used))
	}
	return nil
}

// locate 校验共享/条目并解析出磁盘绝对路径。
func (a *HostingApp) locate(shareID, relPath string) (share.Share, share.Item, string, error) {
	var zero share.Share
	var noItem share.Item
	if a.shares == nil {
		return zero, noItem, "", errors.New("hosting: 共享服务未就绪")
	}
	sh, ok := a.shares.repo.Get(shareID)
	if !ok {
		return zero, noItem, "", fmt.Errorf("hosting: 共享不存在（%s）", shareID)
	}
	item, ok := sh.ItemByPath(relPath)
	if !ok {
		return zero, noItem, "", fmt.Errorf("hosting: 共享索引中没有该文件，请先刷新索引")
	}
	if item.IsDir {
		return zero, noItem, "", errors.New("hosting: 目录不能直接托管，请选择文件")
	}
	abs, err := share.JoinRelPath(sh.RootPath, item.Path)
	if err != nil {
		return zero, noItem, "", fmt.Errorf("hosting: 路径非法: %w", err)
	}
	return sh, item, abs, nil
}

// uploadFile 从 offset 开始把文件内容推给服务端。
//
// offset 来自 BLOB_INIT 的 uploaded：上次中断时服务端已收到的字节数，
// 直接续传，而不是从头再来（大文件重传的代价是分钟级）。
func (a *HostingApp) uploadFile(ctx context.Context, host ports.BlobHost, abs string, size, offset int64) error {
	f, err := os.Open(abs)
	if err != nil {
		return fmt.Errorf("hosting: 打开文件失败: %w", err)
	}
	defer f.Close()

	if offset > size {
		// 服务端临时文件比本地文件还大：说明内容变了或上次传的是别的版本。
		// 这种情况无法就地修复（服务端没有「重置上传」报文），只能提示用户。
		return fmt.Errorf("hosting: 服务端已有 %d 字节，超过当前文件大小 %d，请稍后重试或联系管理员清理残留上传", offset, size)
	}
	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return fmt.Errorf("hosting: 断点续传定位失败: %w", err)
		}
	}

	buf := make([]byte, ports.BlobChunkSize)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, rerr := f.Read(buf)
		if n > 0 {
			if err := host.AppendChunk(ctx, buf[:n]); err != nil {
				return fmt.Errorf("hosting: 上传中断: %w", err)
			}
		}
		if rerr == io.EOF {
			return nil
		}
		if rerr != nil {
			return fmt.Errorf("hosting: 读取文件失败: %w", rerr)
		}
	}
}

// fallbackText 返回服务端给的原因，没有时用兜底文案。
func fallbackText(reason, fallback string) string {
	if reason == "" {
		return fallback
	}
	return reason
}

// hashFile 流式计算 SHA-256 与真实大小。
func hashFile(ctx context.Context, path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()

	h := sha256.New()
	buf := make([]byte, ports.BlobChunkSize)
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return "", 0, err
		}
		n, rerr := f.Read(buf)
		if n > 0 {
			if _, err := h.Write(buf[:n]); err != nil {
				return "", 0, err
			}
			total += int64(n)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return "", 0, rerr
		}
	}
	return hex.EncodeToString(h.Sum(nil)), total, nil
}
