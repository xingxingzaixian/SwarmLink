# Snow Shot 截屏迁移（第一期）Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 在 SwarmLink 内用可抽出的 `shotcore` 重写并对齐 snow-shot 的截图采集 / 标注 / 贴图体验（默认剪贴板出口、可选聊天草稿、手动滚动长截图），且全程 TDD。

**Architecture:** `adapters/screencap` 继续实现 `ports.ScreenCapturer`；`internal/shotcore` 编排延时、滚动拼接、剪贴板与会话，只依赖 `ports`；`adapters/wails.ScreenshotService` 薄封装 OverlayHost + 可选 `DraftSink`；Vue 截屏迁到 `frontend/src/shot/`，禁止依赖聊天 store。

**Tech Stack:** Go（既有模块）、Wails v3、Vue 3 + TypeScript、既有 `infra/clock` Fake、`infra/imagecodec`、`internal/archtest`。

**Spec:** `docs/superpowers/specs/2026-11-29-snowshot-screenshot-migration-design.md`

**仓库约束（AGENTS.md，覆盖本 skill 默认习惯）：**

- **不要**执行 git 命令；**不要**自动提交。每 Task 末尾的「停点」仅列出建议暂存文件，由人提交。
- **前端不写自动化单测**；前端步骤用手动验收清单代替。
- Go 侧严格执行红-绿-重构。

**计划参数（规格 §10 钉死）：**

| 参数 | 值 |
| --- | --- |
| 延时可选项 | 3 / 5 / 10 秒；默认 **5** |
| 滚动抓帧节拍 | **200ms**（`ScrollTick` / 会话内部 ticker） |
| 长图上限 | 高度 ≤ **32768** px，或 RGBA 原始 ≤ **64 MiB**；超限返回明确错误 |

---

## File Structure

```
internal/domain/ports/ports.go              # 扩展 ScreenCapturer；新增 WindowInfo / PhysRect /
                                            # ClipboardImage / DraftSink / EncodedImage
internal/shotcore/
  doc.go                                    # 包说明：无聊天/无 wails 依赖
  stitch.go                                 # ScrollStitcher
  stitch_test.go
  delay.go                                  # DelayGate（可注入 Clock）
  delay_test.go
  session_scroll.go                         # 滚动会话状态（依赖 Capturer 端口）
  session_scroll_test.go
  export.go                                 # Commit 到 Clipboard / DraftSink 的纯编排
  export_test.go
internal/adapters/screencap/
  screencap.go                              # 共享错误/类型助手
  region_*.go                               # CaptureRegion 分平台
  window_*.go                               # ListWindows / CaptureWindow 分平台
  clipboard_*.go                            # ClipboardImage 分平台（或独立 adapters/clipboard）
internal/adapters/wails/
  screenshot_service.go                     # 注入 DraftSink / Clock
  screenshot_overlay.go                     # BeginCapture(delay)、CommitClipboard、CommitDraft
  screenshot_scroll.go                      # BeginScroll / ScrollTick / EndScroll
  screenshot_*_test.go
internal/archtest/arch_test.go              # 新增：shotcore 不得依赖 chat/wails/adapters
frontend/src/shot/
  ScreenshotOverlay.vue                     # 自 views/ 迁入
  PinWindow.vue
  composables/useSelection.ts               # 可选拆分，S1 末或 S3
  index.ts                                  # 再导出
frontend/src/main.ts                        # 改 import 路径
frontend/src/views/ChatView.vue             # 延时/窗口/显示器菜单；不 import shot 内部
frontend/src/api/types.ts / bindings.ts / mock.ts
frontend/bindings/.../screenshotservice.ts  # wails3 generate（人跑或 CI）
```

**依赖方向：**

```
wails.ScreenshotService → shotcore → ports
                       → OverlayHost (wails)
                       → DraftSink? (wails 内实现，调 Emit)
screencap → ports
shotcore ↛ adapters/**, ↛ app/chat, ↛ wails
frontend/src/shot ↛ stores/chat
```

---

## Phase S0 — 地基与红线

### Task 0: shotcore 包骨架 + 架构隔离测试

**Files:**
- Create: `internal/shotcore/doc.go`
- Modify: `internal/archtest/arch_test.go`

- [ ] **Step 1: Write the failing isolation test**

在 `internal/archtest/arch_test.go` 追加：

```go
func TestShotcoreDoesNotDependOnChatOrWailsOrAdapters(t *testing.T) {
	root := moduleRoot(t)
	forbiddenPrefixes := []string{
		modulePath + "/internal/adapters/",
		modulePath + "/internal/app/",
		"github.com/wailsapp/",
	}
	for _, f := range collectGoFiles(t, root) {
		if f.isTest() || !strings.HasPrefix(f.rel, "internal/shotcore/") {
			continue
		}
		for _, imp := range f.imports {
			for _, p := range forbiddenPrefixes {
				if strings.HasPrefix(imp, p) {
					t.Errorf("shotcore 隔离违规：%s 不得 import %q", f.rel, imp)
				}
			}
			if imp == modulePath+"/internal/domain/message" {
				t.Errorf("shotcore 隔离违规：%s 不得 import 聊天 message 包 %q", f.rel, imp)
			}
		}
	}
}
```

（若 `modulePath` 为文件内已有常量则复用；保持与现有测试同一风格。）

- [ ] **Step 2: Run test — expect FAIL（包尚不存在时：测试应跳过空集或仍 PASS）**

先建空包再跑，使测试「有文件可扫」：

```bash
mkdir -p internal/shotcore
```

`doc.go`:

```go
// Package shotcore 是可抽出的截屏内核：会话编排、滚动拼接、剪贴板出口。
//
// 不得依赖聊天应用层、Wails 或任何 adapters 实现；只依赖 domain/ports 与标准库。
package shotcore
```

Run:

```bash
go test ./internal/archtest/ -run TestShotcoreDoesNotDependOnChatOrWailsOrAdapters -count=1
```

Expected: PASS（尚无违规 import）。

- [ ] **Step 3: 加一条「故意违规会被抓住」的辅助断言（可选同文件 helper 单测）**

若现有 `TestRuleHelpersCatchWhatTheyClaim` 模式可扩展，为 shotcore 前缀加一条 belongs 检查；否则本步可跳过。

- [ ] **Step 4: 停点（由人提交）**

建议纳入：`internal/shotcore/doc.go`、`internal/archtest/arch_test.go`。

---

## Phase S1 — 采集：拼接 / 区域 / 延时 / 窗口

### Task 1: ScrollStitcher（纯算法，TDD）

**Files:**
- Create: `internal/shotcore/stitch.go`
- Create: `internal/shotcore/stitch_test.go`

- [ ] **Step 1: Write failing test — vertical overlap stitch**

```go
package shotcore_test

import (
	"testing"

	"github.com/swarmlink/swarmlink/internal/domain/ports"
	"github.com/swarmlink/swarmlink/internal/shotcore"
)

func rgba(w, h int, fill byte) ports.ScreenImage {
	d := make([]byte, w*h*4)
	for i := 0; i < len(d); i += 4 {
		d[i] = fill
		d[i+1] = fill
		d[i+2] = fill
		d[i+3] = 255
	}
	return ports.ScreenImage{Width: w, Height: h, Data: d}
}

// 两帧：高 4、宽 2；第二帧相对第一帧下移 2 行且重叠 2 行内容一致。
func TestStitcherVerticalOverlapExtendsHeight(t *testing.T) {
	s := shotcore.NewStitcher()
	seed := rgba(2, 4, 10)
	s.Reset(seed)

	// frame: 顶部 2 行与 seed 底部 2 行同色 10，底部 2 行新色 20
	frame := rgba(2, 4, 20)
	copy(frame.Data[0:2*2*4], seed.Data[2*2*4:]) // 重叠区

	prev, done, err := s.Ingest(frame)
	if err != nil {
		t.Fatalf("Ingest: %v", err)
	}
	if done {
		t.Fatal("不应在首帧增量后 done")
	}
	out := s.Result()
	if out.Height != 6 { // 4 + (4-2)
		t.Fatalf("height=%d want 6", out.Height)
	}
	if prev.Width != 2 {
		t.Fatalf("preview width")
	}
}
```

- [ ] **Step 2: Run — expect FAIL**

```bash
go test ./internal/shotcore/ -run TestStitcherVerticalOverlapExtendsHeight -count=1
```

Expected: FAIL（`NewStitcher` undefined 或行为不对）。

- [ ] **Step 3: Minimal implementation**

`stitch.go` 要点：

```go
package shotcore

import (
	"fmt"

	"github.com/swarmlink/swarmlink/internal/domain/ports"
)

const (
	MaxStitchHeightPx = 32768
	MaxStitchRGBABytes = 64 << 20
)

type Stitcher struct {
	img ports.ScreenImage
}

func NewStitcher() *Stitcher { return &Stitcher{} }

func (s *Stitcher) Reset(seed ports.ScreenImage) {
	s.img = cloneImage(seed)
}

func (s *Stitcher) Result() ports.ScreenImage { return cloneImage(s.img) }

// Ingest 假定只做竖直向下滚动：在 frame 中寻找与当前图像底部的最大重叠行数，
// 然后追加非重叠后缀。重叠为 0 或整帧相同则返回明确错误 / done。
func (s *Stitcher) Ingest(frame ports.ScreenImage) (preview ports.ScreenImage, done bool, err error) {
	// 实现：行哈希或 memcmp 找 overlap ∈ [0, min(h1,h2)]；
	// overlap == frame.Height → done=true, err=nil（无新内容）；
	// overlap == 0 → err = ErrNoOverlap；
	// 追加后检查 MaxStitch*。
	return ports.ScreenImage{}, false, fmt.Errorf("not implemented")
}
```

Green 步用行级 `bytes.Equal` 自底向上找最大 overlap 替换上述错误返回（YAGNI：不做水平滚、不做缩放）。

- [ ] **Step 4: Run — expect PASS**

```bash
go test ./internal/shotcore/ -run TestStitcherVerticalOverlapExtendsHeight -count=1
```

- [ ] **Step 5: More failing tests then green**

追加并逐个红绿：

```go
func TestStitcherIdenticalFrameDone(t *testing.T) { /* Reset+Ingest 同图 → done */ }
func TestStitcherNoOverlapError(t *testing.T) { /* 完全不同 → ErrNoOverlap */ }
func TestStitcherRejectsWidthMismatch(t *testing.T) { /* 宽不同 → error */ }
func TestStitcherEnforcesMaxHeight(t *testing.T) { /* 超 32768 → error */ }
```

- [ ] **Step 6: 停点** — `internal/shotcore/stitch.go`、`stitch_test.go`

---

### Task 2: ports — PhysRect / CaptureRegion / WindowInfo

**Files:**
- Modify: `internal/domain/ports/ports.go`（ScreenCapturer 段落后）
- Create: `internal/adapters/screencap/fake_test.go` 或 `internal/shotcore/fakecap_test.go`（测试替身）
- Modify: `internal/adapters/screencap/screencap_*.go`（各平台方法；Linux 返回 `ErrUnsupported`）

- [ ] **Step 1: Extend ports（先改接口会让旧实现编译失败 = 红灯信号）**

在 `ports.go` 的 `ScreenCapturer` 上追加：

```go
// PhysRect 是物理像素坐标系中的轴对齐矩形（与 ScreenImage 同一空间）。
type PhysRect struct {
	X, Y, W, H int
}

// WindowInfo 是平台中立的窗口描述；ID 由适配器生成的稳定字符串，域名层不解析。
type WindowInfo struct {
	ID       string
	Title    string
	X, Y     int // DIP
	W, H     int
	Phys     PhysRect
	Focused  bool
}

// 在 ScreenCapturer 接口内追加：
CaptureRegion(ctx context.Context, displayIndex int, r PhysRect) (ScreenImage, error)
ListWindows(ctx context.Context) ([]WindowInfo, error)
CaptureWindow(ctx context.Context, windowID string) (ScreenImage, error)
```

导出既有或新增：

```go
var ErrUnsupported = errors.New("当前平台不支持该截屏能力")
```

（若 `screencap` 已有同名错误，改为 ports 层唯一源，适配器 `return fmt.Errorf("%w: ...", ports.ErrUnsupported)`。）

- [ ] **Step 2: Run compile — expect FAIL on screencap**

```bash
go test ./internal/adapters/screencap/ -count=1
```

Expected: Capturer does not implement ScreenCapturer（缺方法）。

- [ ] **Step 3: Stub methods on all build tags**

`screencap_linux.go` / `other` / `darwin` / `windows`：先全部：

```go
func (c *Capturer) CaptureRegion(ctx context.Context, displayIndex int, r ports.PhysRect) (ports.ScreenImage, error) {
	return ports.ScreenImage{}, fmt.Errorf("%w: CaptureRegion", ports.ErrUnsupported)
}
func (c *Capturer) ListWindows(ctx context.Context) ([]ports.WindowInfo, error) {
	return nil, fmt.Errorf("%w: ListWindows", ports.ErrUnsupported)
}
func (c *Capturer) CaptureWindow(ctx context.Context, windowID string) (ports.ScreenImage, error) {
	return ports.ScreenImage{}, fmt.Errorf("%w: CaptureWindow", ports.ErrUnsupported)
}
```

使 `go test ./internal/adapters/screencap/ ./internal/adapters/wails/ -count=1` 编译通过。

- [ ] **Step 4: Failing test for Linux/unsupported contract**

在 `screencap` 或 `shotcore` 测试中（纯 Go，不依赖真屏）：

```go
func TestCaptureRegionUnsupportedWrapped(t *testing.T) {
	// 使用显式 stub 实现
}
```

更稳：在 `internal/shotcore` 定义 `type StubCapturer` 测试替身，Task 3/5 复用。

- [ ] **Step 5: Windows CaptureRegion 真实现（最小）**

`screencap_windows.go`：对指定 display 的物理矩形，BitBlt 该区域到 RGBA（可先 `CaptureDisplay` 再 CPU 裁剪 —— 第一期可接受）。加：

```go
func TestCaptureRegionClipsToImage(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("windows only")
	}
	// 可选 interactive；默认用裁剪纯函数测
}
```

把「从全屏图裁 PhysRect」抽成可测函数 `CropRGBA(img, r) (ScreenImage, error)` 放在 `screencap/crop.go`（无 build tag），先 TDD 该函数：

```go
func TestCropRGBA(t *testing.T) {
	img := ports.ScreenImage{Width: 4, Height: 4, Data: bytes.Repeat([]byte{1,0,0,255}, 16)}
	out, err := CropRGBA(img, ports.PhysRect{X: 1, Y: 1, W: 2, H: 2})
	if err != nil || out.Width != 2 || out.Height != 2 {
		t.Fatalf("%v %+v", err, out)
	}
}
```

- [ ] **Step 6: macOS CaptureRegion** — `CaptureDisplay` + `CropRGBA`（与 Win 同策略）。

- [ ] **Step 7: ListWindows / CaptureWindow on Win+macOS**

- Windows：`EnumWindows` + 标题 + `GetWindowRect`；ID = strconv of HWND。
- macOS：CGWindowListCopyWindowInfo；ID = window number 字符串。
- 测：单元测解析/过滤逻辑（假数据）；真机标 `t.Skip` unless `SWARMLINK_INTERACTIVE=1`。

- [ ] **Step 8: 停点**

---

### Task 3: DelayGate（可注入 Clock）

**Files:**
- Create: `internal/shotcore/delay.go`
- Create: `internal/shotcore/delay_test.go`

- [ ] **Step 1: Failing test**

```go
func TestDelayGateFiresAfterDuration(t *testing.T) {
	clk := clock.NewFake(time.Unix(0, 0))
	g := shotcore.NewDelayGate(clk)
	var fired atomic.Bool
	g.Start(5*time.Second, func() { fired.Store(true) })
	if fired.Load() {
		t.Fatal("must not fire immediately")
	}
	clk.Advance(4 * time.Second)
	time.Sleep(10 * time.Millisecond) // 让 select 跑一轮；或 DelayGate 暴露同步测试钩子
	if fired.Load() {
		t.Fatal("fired too early")
	}
	clk.Advance(1 * time.Second)
	// 等待回调
	deadline := time.Now().Add(time.Second)
	for !fired.Load() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !fired.Load() {
		t.Fatal("expected fire")
	}
}

func TestDelayGateCancel(t *testing.T) {
	clk := clock.NewFake(time.Unix(0, 0))
	g := shotcore.NewDelayGate(clk)
	var fired atomic.Bool
	g.Start(5*time.Second, func() { fired.Store(true) })
	g.Cancel()
	clk.Advance(10 * time.Second)
	time.Sleep(20 * time.Millisecond)
	if fired.Load() {
		t.Fatal("cancelled gate must not fire")
	}
}
```

若 Fake.After 与 goroutine 竞态难测：DelayGate 用 `Clock.After` 在 goroutine 里 wait，Cancel 关闭 done channel —— 与上测试一致。

- [ ] **Step 2: Run FAIL → Step 3 implement → Step 4 PASS**

- [ ] **Step 5: 停点**

---

### Task 4: ScrollSession（编排 Capturer + Stitcher）

**Files:**
- Create: `internal/shotcore/session_scroll.go`
- Create: `internal/shotcore/session_scroll_test.go`
- Create: `internal/shotcore/stub_capturer_test.go`（或 `export_test` 替身）

- [ ] **Step 1: Failing test**

```go
func TestScrollSessionIngestsTicks(t *testing.T) {
	cap := &stubCapturer{frames: []ports.ScreenImage{frameA, frameB}}
	sess := shotcore.NewScrollSession(cap, 0, ports.PhysRect{X: 0, Y: 0, W: 2, H: 4})
	if err := sess.Start(frameA); err != nil {
		t.Fatal(err)
	}
	prev, status, err := sess.Tick(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	_ = prev
	if status != shotcore.ScrollStatusExtended && status != shotcore.ScrollStatusUnchanged {
		t.Fatalf("status=%v", status)
	}
	img, err := sess.Finish()
	if err != nil || img.Height < 4 {
		t.Fatalf("%v h=%d", err, img.Height)
	}
}
```

`stubCapturer.CaptureRegion` 每次返回队列下一帧。

- [ ] **Step 2–4: 红绿** — `Start` / `Tick` / `Finish` / 超限错误。

- [ ] **Step 5: 停点**

---

## Phase S2 — 出口：剪贴板默认 / DraftSink

### Task 5: ClipboardImage 端口 + 平台实现

**Files:**
- Modify: `internal/domain/ports/ports.go`
- Create: `internal/adapters/screencap/clipboard_*.go`（或 `internal/adapters/clipimage/` —— **选定：`internal/adapters/clipimage/`** 以免 screencap 包膨胀；R2 下 wails 只依赖 ports，由组合根注入）

**选定包名：** `internal/adapters/clipimage`

- [ ] **Step 1: Port**

```go
type ClipboardImage interface {
	WritePNG(ctx context.Context, img ScreenImage) error
}
```

- [ ] **Step 2: Failing test with fake**

```go
type memClip struct{ last ports.ScreenImage; n int }
func (m *memClip) WritePNG(ctx context.Context, img ports.ScreenImage) error {
	m.last = img
	m.n++
	return nil
}
```

真平台：`clipimage_windows.go` 用 CF_HDIB / PNG；`clipimage_darwin.go` 用 pasteboard；Linux `xclip` 或 wl-copy 尽力，失败返回 error。

- [ ] **Step 3: 单元测 PNG 编码辅助（纯 Go）** — `EncodePNG(img) ([]byte, error)` 在 `shotcore` 或 `clipimage` 无 tag 文件，TDD。

- [ ] **Step 4: 停点**

---

### Task 6: DraftSink + Export 编排（CommitClipboard vs CommitDraft）

**Files:**
- Modify: `internal/domain/ports/ports.go`
- Create: `internal/shotcore/export.go`
- Create: `internal/shotcore/export_test.go`
- Modify: `internal/adapters/wails/screenshot_overlay.go`
- Modify: `internal/adapters/wails/screenshot_service.go`（Deps）
- Modify: frontend API + `ScreenshotOverlay.vue`（finish / sendToChat）

- [ ] **Step 1: Ports**

```go
type EncodedImage struct {
	MIME   string
	Width  int
	Height int
	Data   []byte // raw, not base64
}

type DraftSink interface {
	AcceptDraft(ctx context.Context, img EncodedImage) error
}
```

- [ ] **Step 2: Failing export tests**

```go
func TestExportClipboardDoesNotCallDraft(t *testing.T) {
	clip := &memClip{}
	draft := &countingDraft{}
	err := shotcore.ExportClipboard(context.Background(), clip, sampleRGBA())
	if err != nil || clip.n != 1 || draft.n != 0 {
		t.Fatalf("clip=%d draft=%d err=%v", clip.n, draft.n, err)
	}
}

func TestExportDraftCallsSinkOnly(t *testing.T) {
	draft := &countingDraft{}
	enc := ports.EncodedImage{MIME: "image/jpeg", Width: 1, Height: 1, Data: jpegBytes}
	if err := shotcore.ExportDraft(context.Background(), draft, enc); err != nil || draft.n != 1 {
		t.Fatal(err)
	}
}
```

- [ ] **Step 3: Implement `ExportClipboard` / `ExportDraft`**

- [ ] **Step 4: Wails API**

- `CommitClipboard(dataB64, w, h)`：解码 → 转 ScreenImage 或 PNG 字节 → `ClipboardImage.WritePNG` → `closeOverlaySession`；**不** Emit `screenshot:ready`。
- `CommitDraft(...)`：原 `CommitOverlay` 行为（校验 ≤512KB → Emit）。
- 保留 `CommitOverlay` 作 deprecated 别名并 **改为调用 CommitClipboard**，或删除并更新 bindings —— **选定：删除语义替换**：`CommitOverlay` 重命名成本高；改为：

```go
// CommitOverlay 兼容旧前端：行为改为写入剪贴板（规格默认出口）。
// 新前端应调 CommitClipboard / CommitDraft。
func (s *ScreenshotService) CommitOverlay(...) error {
	return s.CommitClipboard(...)
}
```

并新增 `CommitDraft`。

Wails 内 DraftSink 实现：

```go
type eventDraftSink struct{ emit func(string, ScreenshotDTO) }
func (e eventDraftSink) AcceptDraft(ctx context.Context, img ports.EncodedImage) error {
	e.emit(EventScreenshotReady, ScreenshotDTO{...})
	return nil
}
```

- [ ] **Step 5: Go tests for service with fake Overlay + memClip + countingDraft**

参照 `screenshot_pin_test.go` 的装配方式。

- [ ] **Step 6: Frontend（无单测）**

- `finish()` → `commitClipboard`（需先扩展 `api/types` + bindings + mock）。
- 新增 `sendToChat()` → `commitDraft`；快捷键 Ctrl+Enter。
- Enter 仍调 `finish`。
- 工具栏：「完成」主按钮；「发到聊天」次按钮。
- 手动验收：Enter 后系统剪贴板有图且聊天无草稿；Ctrl+Enter 有草稿。

- [ ] **Step 7: 停点**

---

### Task 7: BeginCapture 延时选项接线

**Files:**
- Modify: `screenshot_overlay.go` — `BeginCapture(mode string, delaySec int)`
- Modify: `main_wails.go` / Deps 注入 `ports.Clock`
- Modify: Chat 工具栏菜单：延时 3/5/10
- Modify: bindings

- [ ] **Step 1: Service 级测试（fake clock + 记录是否打开 overlay）**

```go
func TestBeginCaptureDelayWaits(t *testing.T) {
	// delaySec=5 时，Advance(4s) 前 Overlay.Open 次数为 0；Advance(5s) 后为 1
}
```

因 Open 异步，DelayGate 回调里再调内部 `beginCaptureNow`。

- [ ] **Step 2: 红绿实现**

- [ ] **Step 3: 前端菜单 + 手动验收**

- [ ] **Step 4: 停点**

---

### Task 8: 滚动 API 接线 + Overlay 滚动模式 UI

**Files:**
- Create: `internal/adapters/wails/screenshot_scroll.go`
- Create: `internal/adapters/wails/screenshot_scroll_test.go`
- Modify: `frontend/src/shot/ScreenshotOverlay.vue`
- Move: `views/ScreenshotOverlay.vue` → `src/shot/`（更新 `main.ts`）

- [ ] **Step 1: Go tests for BeginScroll / Tick / EndScroll with stub capturer injected via Deps**

- [ ] **Step 2: Implement scroll methods on ScreenshotService**

- [ ] **Step 3: Move Vue files to `frontend/src/shot/`；确认无 `stores/chat` import（`rg stores/chat frontend/src/shot` 为空）

- [ ] **Step 4: UI** — 「滚动」按钮；滚动中预览；「完成滚动」；Linux 隐藏/禁用滚动入口。

- [ ] **Step 5: 手动验收清单（Win 或 macOS）**

1. 框选可滚动页面区域 → 滚动 → 滚轮 → 预览变长 → 完成滚动 → 标注 → Enter 进剪贴板。  
2. 无新内容时有提示。  
3. Esc 可退出滚动或整次截屏。

- [ ] **Step 6: 停点**

---

### Task 9: 一键「当前显示器 / 焦点窗口」

**Files:**
- Modify: Wails service + Chat 菜单
- Modify: Overlay 支持「预置选区」启动（整屏或窗口边界）

- [ ] **Step 1: Go** — `BeginCaptureDisplay(index)` / `BeginCaptureFocusedWindow()` 测试（stub）。

- [ ] **Step 2: 实现** — 抓取后仍开覆盖层，选区初始化为全图或窗口矩形（前端 GetOverlayImage 后设 selection）。

- [ ] **Step 3: 手动验收**

- [ ] **Step 4: 停点**

---

## Phase S3 — 标注对齐

### Task 10: 模糊工具

**Files:**
- Modify: `frontend/src/shot/ScreenshotOverlay.vue`（或 composable）

- [ ] **Step 1: 在 `Tool` 联合类型增加 `'blur'`；快捷键（如 `B`）**

- [ ] **Step 2: 绘制** — 对选区矩形做 canvas 区域降采样再放大（或 stackBlur）；写入 annotations。

- [ ] **Step 3: 工具栏按钮；手动验收：模糊区域导出后仍模糊（剪贴板 PNG）。

- [ ] **Step 4: 停点**

（可选）拆 `useAnnotations.ts` / `useSelection.ts` —— 若本 Task 使 SFC 更难改，先拆再加 blur。

---

## Phase S4 — 贴图增强

### Task 11: 剪贴板贴图 + 恢复列表

**Files:**
- Modify: `internal/adapters/wails/screenshot_pin.go`
- Modify: `screenshot_pin_test.go`
- Modify: `frontend/src/shot/PinWindow.vue`
- Modify: 设置或托盘入口「恢复贴图」（最小：主窗菜单）

- [ ] **Step 1: Failing tests**

```go
func TestPinFromPNGBytes(t *testing.T) { /* 非法字节 error；合法创建 pin */ }
func TestPinRecordPersistRoundTrip(t *testing.T) { /* 序列化路径 + 恢复 */ }
```

持久化位置：用户数据目录下 `pins.json` + 图片 blob（YAGNI：先内存列表 + 进程内恢复；磁盘在同 Task 若测试要求再加）。**选定：进程内关闭记录 + 可选磁盘**，磁盘格式：

```go
type pinRecord struct {
	ID int
	Path string // PNG on disk
	X, Y int
}
```

- [ ] **Step 2: 红绿实现**

- [ ] **Step 3: UI** — Pin 窗口「从剪贴板贴」走 shell API；恢复列表。

- [ ] **Step 4: 手动验收**

- [ ] **Step 5: 停点**

---

## Phase S5 — 收尾

### Task 12: 绑定生成、文档、验收清单

**Files:**
- Regenerate: `frontend/bindings/**`（`wails3 generate bindings ...`）
- Modify: `CHANGELOG.md`（人审）
- Create: `docs/superpowers/plans/2026-11-29-snowshot-screenshot-migration-acceptance.md`（Win/macOS 手册勾选）

- [ ] **Step 1: 生成 bindings，更新 `api/types.ts` / `bindings.ts` / `mock.ts` 使编译通过**

- [ ] **Step 2: `go test ./internal/shotcore/ ./internal/adapters/screencap/ ./internal/adapters/clipimage/ ./internal/adapters/wails/ ./internal/archtest/ -count=1`**

Expected: PASS

- [ ] **Step 3: 填写验收清单并在真机过一遍 S1–S4**

- [ ] **Step 4: 停点 — 由人提交与打 tag**

---

## Spec coverage（自检）

| 规格条目 | Task |
| --- | --- |
| shotcore 解耦 / 禁聊天依赖 | 0, 8 |
| ScrollStitcher 手动滚轮 | 1, 4, 8 |
| CaptureRegion / 窗口 / 显示器 | 2, 9 |
| 延时 3/5/10 默认 5 | 3, 7 |
| 剪贴板默认出口 | 5, 6 |
| Ctrl+Enter DraftSink | 6 |
| 模糊标注 | 10 |
| 贴图增强 | 11 |
| Linux ErrUnsupported | 2 |
| TDD / archtest | 0–6, 12 |
| 不拷 GPL | 全程（只对照行为） |
| 独立 App 预留路径 | 0, 6, 8 |

## 类型一致性备忘

- `ports.PhysRect` / `WindowInfo` / `EncodedImage` / `ClipboardImage` / `DraftSink`
- `shotcore.Stitcher` / `DelayGate` / `ScrollSession` / `ExportClipboard` / `ExportDraft`
- Wails：`CommitClipboard`、`CommitDraft`、`BeginScroll`、`ScrollTick`、`EndScroll`；`CommitOverlay` → 剪贴板
- 前端：`commitClipboard` / `commitDraft`；目录 `frontend/src/shot/`

---

## Execution handoff

Plan complete and saved to `docs/superpowers/plans/2026-11-29-snowshot-screenshot-migration.md`.

**Two execution options:**

1. **Subagent-Driven（推荐）** — 每 Task 派一个新子代理，Task 间复核  
2. **Inline Execution** — 本会话按 executing-plans 批量推进并设检查点  

**Which approach?**
