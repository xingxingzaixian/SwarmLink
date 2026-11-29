package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/swarmlink/swarmlink/internal/adapters/store/mem"
	"github.com/swarmlink/swarmlink/internal/domain/identity"
	"github.com/swarmlink/swarmlink/internal/domain/ports"
	"github.com/swarmlink/swarmlink/internal/domain/share"
	"github.com/swarmlink/swarmlink/internal/domain/transfer"
	"github.com/swarmlink/swarmlink/internal/infra/clock"
	"github.com/swarmlink/swarmlink/internal/infra/eventbus"
)

// C-03 / C-04 的应用层用例：用假的 BlobHost 驱动，
// 验的是「算哈希 → 申请 → 断点续传 → 回填索引」与「流式落盘 → 校验 → 提交」。

type fakeBlobHost struct {
	mu        sync.Mutex
	connected bool
	initRes   ports.BlobInitResult
	initErr   error
	initCalls int
	chunks    [][]byte
	finishRes ports.BlobFinishResult
	released  []string
	usage     ports.BlobUsage
}

func (f *fakeBlobHost) Connected() bool { return f.connected }

func (f *fakeBlobHost) Init(context.Context, ports.BlobInitRequest) (ports.BlobInitResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.initCalls++
	return f.initRes, f.initErr
}

func (f *fakeBlobHost) AppendChunk(_ context.Context, data []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.chunks = append(f.chunks, append([]byte(nil), data...))
	return nil
}

func (f *fakeBlobHost) Finish(context.Context, string, string) (ports.BlobFinishResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.finishRes, nil
}

func (f *fakeBlobHost) Release(_ context.Context, refID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.released = append(f.released, refID)
	return nil
}

func (f *fakeBlobHost) Usage(context.Context) (ports.BlobUsage, error) {
	return f.usage, nil
}

func (f *fakeBlobHost) Open(context.Context, string) (ports.BlobReader, error) {
	return nil, errors.New("测试里不走这条路径")
}

func (f *fakeBlobHost) chunkBytes() []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []byte
	for _, c := range f.chunks {
		out = append(out, c...)
	}
	return out
}

// testSink 把临时文件与最终路径都放在一个临时目录里。
type testSink struct{ dir string }

func (s *testSink) Create(jobID, rawName string) (ports.SinkHandle, error) {
	return ports.SinkHandle{
		JobID:     jobID,
		TempPath:  filepath.Join(s.dir, jobID+".part"),
		FinalPath: filepath.Join(s.dir, rawName),
	}, nil
}

func (s *testSink) CreateIn(req ports.SinkRequest) (ports.SinkHandle, error) {
	final := filepath.Join(s.dir, filepath.FromSlash(req.RelPath))
	if err := os.MkdirAll(filepath.Dir(final), 0o755); err != nil {
		return ports.SinkHandle{}, err
	}
	return ports.SinkHandle{
		JobID:     req.JobID,
		TempPath:  final + ".part",
		FinalPath: final,
	}, nil
}

func (s *testSink) Root() string                  { return s.dir }
func (s *testSink) AdoptRoot(batchID, abs string) {}

func (s *testSink) Commit(h ports.SinkHandle) (string, error) {
	if err := os.Rename(h.TempPath, h.FinalPath); err != nil {
		return "", err
	}
	return h.FinalPath, nil
}

func (s *testSink) Abort(h ports.SinkHandle) error { return os.Remove(h.TempPath) }

type fakeBlobReader struct {
	data []byte
	r    *bytes.Reader
	head ports.BlobHead
}

func (f *fakeBlobReader) Read(p []byte) (int, error) { return f.r.Read(p) }
func (f *fakeBlobReader) Head() ports.BlobHead       { return f.head }
func (f *fakeBlobReader) Close() error               { return nil }

func newHostingFixture(t *testing.T) (*ShareApp, *fakeBlobHost, *HostingApp, share.Share) {
	t.Helper()
	f := newShareFixture(t)
	writeFile(t, filepath.Join(f.rootDir, "a.txt"), "hello")
	sh := f.publish(t, share.Visibility{Type: share.VisibilityAll})

	host := &fakeBlobHost{
		connected: true,
		initRes:   ports.BlobInitResult{Status: ports.BlobStatusNeed, RefID: "ref-1"},
		finishRes: ports.BlobFinishResult{OK: true, RefID: "ref-1"},
	}
	ha := NewHostingApp(f.app, f.clk, eventbus.New(), nil)
	ha.SetBlobHost(host)
	return f.app, host, ha, sh
}

func TestHostFileUploadsAndMarksIndex(t *testing.T) {
	appShare, host, ha, sh := newHostingFixture(t)

	res, err := ha.HostFile(context.Background(), sh.ID, "a.txt")
	if err != nil {
		t.Fatalf("HostFile: %v", err)
	}
	sum := sha256.Sum256([]byte("hello"))
	want := hex.EncodeToString(sum[:])
	if res.Hash != want || res.Size != 5 {
		t.Fatalf("结果：%+v", res)
	}
	if got := string(host.chunkBytes()); got != "hello" {
		t.Fatalf("服务端收到 %q", got)
	}

	// 索引必须回填哈希：别人要从清单里拿 hash 才能回源。
	updated, ok := appShare.repo.Get(sh.ID)
	if !ok {
		t.Fatal("共享丢失")
	}
	item, ok := updated.ItemByPath("a.txt")
	if !ok || item.Hash != want {
		t.Fatalf("索引未回填哈希：%+v", item)
	}
}

func TestHostFileDedupSkipsUpload(t *testing.T) {
	_, host, ha, sh := newHostingFixture(t)
	host.initRes = ports.BlobInitResult{Status: ports.BlobStatusExists, RefID: "ref-9"}

	res, err := ha.HostFile(context.Background(), sh.ID, "a.txt")
	if err != nil {
		t.Fatalf("HostFile: %v", err)
	}
	if !res.Dedup {
		t.Error("秒传应标记 Dedup")
	}
	if len(host.chunkBytes()) != 0 {
		t.Fatal("秒传时不该上传任何字节")
	}
}

func TestHostFileQuotaRejected(t *testing.T) {
	appShare, host, ha, sh := newHostingFixture(t)
	host.initRes = ports.BlobInitResult{
		Status: ports.BlobStatusQuota,
		Reason: "已达托管配额（已用 9 MB / 配额 10 MB）",
	}

	_, err := ha.HostFile(context.Background(), sh.ID, "a.txt")
	if err == nil {
		t.Fatal("超配额必须报错")
	}
	if !bytes.Contains([]byte(err.Error()), []byte("已达托管配额")) {
		t.Fatalf("错误里必须保留服务端原因：%v", err)
	}
	updated, _ := appShare.repo.Get(sh.ID)
	if item, _ := updated.ItemByPath("a.txt"); item.Hash != "" {
		t.Fatal("失败时不能回填哈希")
	}
}

func TestUnhostFileReleasesRef(t *testing.T) {
	appShare, host, ha, sh := newHostingFixture(t)

	if _, err := ha.HostFile(context.Background(), sh.ID, "a.txt"); err != nil {
		t.Fatalf("HostFile: %v", err)
	}
	// 取消托管时要靠「已托管路径再 INIT 一次」换回 ref_id。
	host.initRes = ports.BlobInitResult{Status: ports.BlobStatusExists, RefID: "ref-1"}

	if err := ha.UnhostFile(context.Background(), sh.ID, "a.txt"); err != nil {
		t.Fatalf("UnhostFile: %v", err)
	}
	if len(host.released) != 1 || host.released[0] != "ref-1" {
		t.Fatalf("释放的引用：%v", host.released)
	}
	updated, _ := appShare.repo.Get(sh.ID)
	if item, _ := updated.ItemByPath("a.txt"); item.Hash != "" {
		t.Fatal("取消托管后索引里的哈希必须清空")
	}
}

func TestDownloadFromBlobWritesAndCommits(t *testing.T) {
	dir := t.TempDir()
	store := mem.NewMessages(clock.New())
	a := NewTransferApp(identity.NodeID{}, store, &testSink{dir: dir}, nil, nil,
		eventbus.New(), clock.New(), nil)

	data := []byte("hello blob")
	sum := sha256.Sum256(data)
	job, err := a.DownloadFromBlob(context.Background(), BlobDownloadRequest{
		BatchID: "b1", RelPath: "共享/a.txt", FileName: "a.txt",
		FileHash: hex.EncodeToString(sum[:]), FileSize: int64(len(data)),
		Open: func(context.Context) (ports.BlobReader, error) {
			return &fakeBlobReader{
				data: data, r: bytes.NewReader(data),
				head: ports.BlobHead{Hash: hex.EncodeToString(sum[:]), Size: int64(len(data)), Name: "a.txt"},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("DownloadFromBlob: %v", err)
	}
	if job.Status != transfer.StateDone {
		t.Fatalf("任务状态 = %s", job.Status)
	}
	got, err := os.ReadFile(filepath.Join(dir, "共享", "a.txt"))
	if err != nil {
		t.Fatalf("最终文件不存在: %v", err)
	}
	if string(got) != string(data) {
		t.Fatalf("内容 = %q", string(got))
	}
}

func TestDownloadFromBlobHashMismatchFails(t *testing.T) {
	dir := t.TempDir()
	a := NewTransferApp(identity.NodeID{}, mem.NewMessages(clock.New()), &testSink{dir: dir},
		nil, nil, eventbus.New(), clock.New(), nil)

	data := []byte("tampered")
	_, err := a.DownloadFromBlob(context.Background(), BlobDownloadRequest{
		BatchID: "b1", RelPath: "共享/a.txt", FileName: "a.txt",
		FileHash: hex.EncodeToString(make([]byte, 32)), // 全零哈希，必然不匹配
		FileSize: int64(len(data)),
		Open: func(context.Context) (ports.BlobReader, error) {
			return &fakeBlobReader{data: data, r: bytes.NewReader(data), head: ports.BlobHead{Size: int64(len(data))}}, nil
		},
	})
	if err == nil {
		t.Fatal("哈希不匹配必须失败")
	}
	// 提交不能被调用：临时文件还在，最终文件不该出现。
	if _, statErr := os.Stat(filepath.Join(dir, "共享", "a.txt")); statErr == nil {
		t.Fatal("校验失败时不该产出最终文件")
	}
}
