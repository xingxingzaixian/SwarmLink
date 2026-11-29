package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/swarmlink/swarmlink/internal/domain/identity"
	"github.com/swarmlink/swarmlink/internal/domain/message"
	"github.com/swarmlink/swarmlink/internal/domain/ports"
	"github.com/swarmlink/swarmlink/internal/domain/transfer"
	"github.com/swarmlink/swarmlink/internal/infra/eventbus"
)

// 从服务端回源下载（C-04）。
//
// 与 P2P 下载的差别：
//   - 没有逐块 ACK，也没有位图协商：服务端是一次性顺序推完整个文件；
//   - 没有断点续传（服务端不支持 Range 类请求），失败只能整份重下；
//   - 数据源由调用方注入（Open 回调），TransferApp 不依赖服务端适配器。
//
// 为什么仍然走 TransferApp：落盘、临时文件、任务记账、进度事件、
// 校验与提交这一整套语义必须与 P2P 完全一致，否则同一份文件在任务
// 列表里会出现两套状态机。

// BlobDownloadRequest 描述一次服务端回源下载。
type BlobDownloadRequest struct {
	ShareID string
	// PeerID 是共享方（owner），用于任务展示与「谁的文件」这一归属。
	PeerID   identity.NodeID
	BatchID  string
	RelPath  string
	FileName string
	// FileHash 是期望的 SHA-256；空表示不校验（服务端没给）。
	FileHash string
	// FileSize 是清单里的大小；0 表示以服务端 HEAD 为准。
	FileSize int64
	// Open 打开内容流。
	Open func(ctx context.Context) (ports.BlobReader, error)
}

// DownloadFromBlob 从服务端拉取托管内容并落盘。
//
// 同步执行：调用方（ShareApp.Download 的批量循环）负责并发与去重；
// 这里的错误一律带上可读原因，因为它会直接成为界面上的失败提示。
func (a *TransferApp) DownloadFromBlob(ctx context.Context, req BlobDownloadRequest) (transfer.Job, error) {
	if req.Open == nil {
		return transfer.Job{}, errors.New("transfer: 未提供内容源")
	}
	chunkSize := a.ChunkSize
	if chunkSize <= 0 {
		chunkSize = transfer.DefaultChunkSize
	}
	jobID := message.NewID()
	now := a.clk.Now()
	job := transfer.Job{
		JobID:       jobID,
		PeerID:      req.PeerID,
		FileName:    req.FileName,
		FileSize:    req.FileSize,
		FileHash:    req.FileHash,
		ChunkSize:   chunkSize,
		TotalChunks: transfer.ChunkCount(req.FileSize, chunkSize),
		Direction:   transfer.DirectionRecv,
		Status:      transfer.StateTransferring,
		BatchID:     req.BatchID,
		RelPath:     req.RelPath,
		CreatedAt:   now,
		UpdatedAt:   now,
	}

	var handle ports.SinkHandle
	var err error
	if req.BatchID != "" {
		handle, err = a.sink.CreateIn(ports.SinkRequest{
			JobID: jobID, BatchID: req.BatchID, RelPath: req.RelPath,
		})
	} else {
		handle, err = a.sink.Create(jobID, req.FileName)
	}
	if err != nil {
		return transfer.Job{}, fmt.Errorf("transfer: 分配落盘路径失败: %w", err)
	}
	job.TempPath = handle.TempPath
	job.LocalPath = handle.FinalPath
	_ = a.store.UpsertJob(job)

	reader, err := req.Open(ctx)
	if err != nil {
		a.failBlobJob(job, err)
		return job, err
	}
	defer reader.Close()

	head := reader.Head()
	total := job.FileSize
	if total <= 0 {
		total = head.Size
	}
	if total > 0 && total != job.FileSize {
		job.FileSize = total
		job.TotalChunks = transfer.ChunkCount(total, chunkSize)
	}
	bitmap := transfer.NewChunkBitmap(job.TotalChunks)
	job.Bitmap = bitmap.Copy()

	f, err := os.OpenFile(handle.TempPath, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		a.failBlobJob(job, fmt.Errorf("transfer: 打开临时文件失败: %w", err))
		return job, err
	}

	hasher := sha256.New()
	buf := make([]byte, chunkSize)
	var done int64
	idx := 0
	var rate transfer.RateMeter
	lastEmit := time.Time{}

	for {
		if err := ctx.Err(); err != nil {
			_ = f.Close()
			a.failBlobJob(job, err)
			return job, err
		}
		n, rerr := io.ReadFull(reader, buf)
		if n > 0 {
			if _, werr := f.Write(buf[:n]); werr != nil {
				_ = f.Close()
				a.failBlobJob(job, fmt.Errorf("transfer: 写入失败: %w", werr))
				return job, werr
			}
			hasher.Write(buf[:n])
			done += int64(n)
			bitmap.Set(idx)
			idx++
			job.Completed = done
			job.UpdatedAt = a.clk.Now()
			// 位图按块标记：界面的百分比直接来自它，不需要第二套进度口径。
			if idx%16 == 0 {
				_ = a.store.SaveBitmap(job.JobID, bitmap, int64(bitmap.CompletedCount()))
			}
			if a.bus != nil && a.clk.Now().Sub(lastEmit) >= a.progressInterval() {
				lastEmit = a.clk.Now()
				rate.Advance(done, lastEmit)
				a.bus.Publish(eventbus.TopicTransferProgress, eventbus.TransferProgress{
					JobID:   job.JobID,
					PeerID:  job.PeerID.String(),
					Percent: percentOf(bitmap.CompletedCount(), job.TotalChunks),
					Speed:   rate.Speed(),
					ETA:     rate.ETA(job.FileSize - done),
					Status:  string(transfer.StateTransferring),
				})
			}
		}
		if rerr == io.EOF || rerr == io.ErrUnexpectedEOF {
			break
		}
		if rerr != nil {
			_ = f.Close()
			a.failBlobJob(job, fmt.Errorf("transfer: 读取托管内容失败: %w", rerr))
			return job, rerr
		}
	}

	_ = f.Close()
	job.Bitmap = bitmap.Copy()
	job.Completed = done
	job.Status = transfer.StateVerifying
	job.UpdatedAt = a.clk.Now()
	_ = a.store.UpsertJob(job)

	// 校验：大小与整体哈希。服务端已经校验过上传时的哈希，这里再算一次
	// 是为了防「传输环节出错」与「服务端内容被替换」——校验失败的后果是
	// 用户拿到一个内容不对但名字对的文件，比失败难发现得多。
	got := hex.EncodeToString(hasher.Sum(nil))
	if job.FileHash != "" && got != job.FileHash {
		err := fmt.Errorf("transfer: 内容校验失败（期望 %s，实际 %s）", shortHash(job.FileHash), shortHash(got))
		a.failBlobJob(job, err)
		return job, err
	}
	if total > 0 && done != total {
		err := fmt.Errorf("transfer: 内容不完整（%d / %d 字节）", done, total)
		a.failBlobJob(job, err)
		return job, err
	}
	if job.FileHash == "" {
		// 清单没给哈希时，把实际哈希记下来：任务详情里至少还能对照。
		job.FileHash = got
	}

	final, err := a.sink.Commit(handle)
	if err != nil {
		// 提交失败是本地落盘问题，不是内容问题：状态必须收敛，
		// 否则任务永远停在 verifying，界面是一条永远转圈的进度条。
		a.failBlobJob(job, fmt.Errorf("transfer: 提交文件失败: %w", err))
		return job, err
	}

	job.Status = transfer.StateDone
	job.LocalPath = final
	job.Error = ""
	job.UpdatedAt = a.clk.Now()
	_ = a.store.UpsertJob(job)

	if a.bus != nil {
		a.bus.Publish(eventbus.TopicTransferDone, eventbus.TransferDone{
			JobID: job.JobID, PeerID: job.PeerID.String(), Path: final,
		})
	}
	return job, nil
}

// failBlobJob 收敛失败状态并发事件。
//
// 临时文件不删：与 P2P 失败路径一致（同一路径再次到达时会被覆盖或续传），
// 删掉反而让「重试」多一次完整的重新分配。
func (a *TransferApp) failBlobJob(job transfer.Job, err error) {
	job.Status = transfer.StateFailed
	job.Error = err.Error()
	job.UpdatedAt = a.clk.Now()
	_ = a.store.UpsertJob(job)
	if a.bus != nil {
		a.bus.Publish(eventbus.TopicTransferError, eventbus.TransferError{
			JobID: job.JobID, PeerID: job.PeerID.String(), Err: err,
		})
	}
}

func shortHash(h string) string {
	if len(h) <= 12 {
		return h
	}
	return h[:12] + "…"
}
