# Snow Shot 截屏能力迁移到 SwarmLink（第一期）设计

**日期**：2026-11-29  
**状态**：设计待用户确认规格后进入实施计划  
**范围**：截图采集 + 标注 + 贴图（不含 OCR / 录屏 / MCP）  
**策略**：在 SwarmLink 的 Go + Wails + Vue 栈内**能力对齐重写**；不拷贝 snow-shot GPL 源码  
**参照**：snow-shot 行为与交互；现有 `docs/plans/2026-10-20-screenshot-design.md`（部分已过时）

---

## 1. 目标与非目标

### 1.1 目标

用 snow-shot 级的截屏体验**替换并增强** SwarmLink 现有截屏工具，并保证：

1. **功能对齐（第一期）**：区域截图、延时、焦点窗口、当前显示器、选区手动滚动长截图、标注补齐（含模糊）、贴图增强、剪贴板默认出口、可选进聊天草稿。
2. **TDD**：无生产行为代码除非先有失败测试。
3. **可拆分**：截屏内核（`shotcore`）与聊天壳解耦，便于后续单独发布为独立截屏应用。
4. **平台**：Windows 与 macOS 同等优先；Linux 对窗口捕获与滚动明确降级。

### 1.2 非目标（本期不做）

- OCR、二维码、表格识别、翻译、AI 转换
- 屏幕录制（视频 / GIF / APNG / WebP）
- MCP
- 自动滚动拼接（手动滚轮拼接之后可另开一期）
- 图片拼接/分割/全屏画布（独立图像工坊）
- 拷贝或链接 snow-shot 的 GPL 实现
- Linux Wayland 抓屏（维持现有限制）

### 1.3 已确认决策摘要

| 议题 | 决策 |
| --- | --- |
| 范围分期 | 第一期 = 采集 → 出口 → 标注 → 贴图 |
| 迁移策略 | 能力对齐重写（非进程调用、非 FFI 嵌 GPL） |
| 平台 | Win + macOS 对等；Linux 降级 |
| 默认出口 | 确认后**只写入剪贴板**（接近 snow-shot） |
| 聊天入口 | Enter = 复制结束；Ctrl+Enter = 进聊天草稿（工具栏有对应按钮） |
| 工具栏外观 | **保留** SwarmLink 深色紧凑形态，只加能力 |
| 滚动长截图 | 选区 + **手动滚轮**拼接；自动滚后置 |
| 架构路线 | 在现有截屏栈上增量扩展，并抽出可复用 `shotcore` |
| 独立发布 | 开发期按可抽出的内核边界约束耦合 |

---

## 2. 架构

### 2.1 两层结构（为独立 App 预留）

```
┌─ shotcore（可复用内核）─────────────────────────────────┐
│  Go: ScreenCapturer 扩展 / ScrollStitcher / Clipboard   │
│  Vue: Overlay + Pin + composables（无聊天依赖）         │
│  出口策略: Clipboard | File | Pin | DraftSink?（可选）  │
└─────────────────────────────────────────────────────────┘
              ▲ 装配（本期）                ▲ 将来
              │                             │
     SwarmLink shell                 Standalone shell
     热键 + 主窗 + DraftSink          托盘 + 独立设置
```

**硬约束**

- Go 内核包路径定为 `internal/shotcore/`，不得 import 聊天、群、传输、联系人、Wails 业务服务。
- Vue 截屏模块路径定为 `frontend/src/shot/`，不得 import `stores/chat` 等聊天模块。
- `DraftSink` 仅由 SwarmLink shell 注入；standalone 可不安装该 sink。
- 截屏相关配置/快捷键键值自成一段，不与聊天设置缠在一起。

### 2.2 与现有栈的关系

保留并扩展：

- `ports.ScreenCapturer` / `ScreenImage` / `Display`
- `adapters/screencap` 各平台实现
- `adapters/wails` 中的 OverlayHost / Pin 窗口编排（薄封装，核心逻辑下沉 shotcore）
- `ScreenshotOverlay.vue` / `PinWindow.vue`（迁入 `frontend/src/shot/`，外观不变）

新增：

- `ScrollSession` + `ScrollStitcher`（拼接算法平台无关）
- `ClipboardImage` 端口与平台写入
- `DraftSink` 接口（SwarmLink 实现：发 `screenshot:ready` / 写草稿）

### 2.3 交付切片（实施顺序）

| 切片 | 内容 |
| --- | --- |
| **S1 采集** | 延时、焦点窗口、当前显示器；滚动会话 + 手动滚轮拼接 |
| **S2 出口** | Enter→剪贴板；Ctrl+Enter→DraftSink；另存/贴图保留 |
| **S3 标注** | 模糊等缺口；工具栏信息架构微调但不改视觉语言 |
| **S4 贴图** | 剪贴板贴图、关闭后恢复、多贴图管理 |

每一切片：测试先红 → 最小实现 → 重构；可独立回顾。

---

## 3. 用户流程与数据流

### 3.1 区域截图（主路径）

1. 全局热键或聊天工具栏触发 `BeginCapture`（可选 `delaySec`）。
2. 多屏覆盖层 → 框选 → 可选标注。
3. **Enter**（或「完成」）：合成 → **剪贴板** → 关闭覆盖层；**不**自动进草稿。
4. **Ctrl+Enter**（或「发到聊天」）：合成 → 按聊天预算压缩 → `DraftSink` → 回主窗口草稿条。
5. 另存 / 贴图：保留现有快捷键与按钮（Ctrl+S / F3 等）。

### 3.2 滚动长截图（手动滚轮）

1. 已有选区后进入「滚动」模式。
2. 覆盖层对选区做输入穿透，滚轮落到下层窗口；用户自行滚动。
3. Go 按节拍 `CaptureRegion` → `ScrollStitcher.Ingest` → 缩略预览。
4. 「完成滚动」→ 长图回到普通选区/标注态 → 再走 §3.1 出口。

### 3.3 一键采集

- **当前显示器** / **焦点窗口**：抓取后进入已有选区的标注态（或极短确认），出口同 §3.1。
- **延时 N 秒**：可取消倒计时 → 再进入区域或一键模式。

### 3.4 出口与体积

| 出口 | 形态 | 大小策略 |
| --- | --- | --- |
| 剪贴板 | 尽量无损 PNG/位图 | 可高于聊天上限 |
| 聊天草稿 | JPEG | 目标 ≤460KB；协议硬顶 512KB |
| 另存 | PNG | 本地文件 |
| 贴图 | 内存原图像素 | 不经聊天压缩 |

---

## 4. 组件与接口

### 4.1 Domain 端口（扩展 / 新增）

```text
ScreenCapturer（扩展）
  CaptureRegion(ctx, displayIndex, physRect) (ScreenImage, error)
  ListWindows(ctx) ([]WindowInfo, error)
  CaptureWindow(ctx, windowID) (ScreenImage, error)
  // 既有: Capture / Displays / CaptureDisplay
  // Linux: ListWindows / CaptureWindow / 滚动相关返回 ErrUnsupported

ScrollStitcher（新，纯算法）
  Reset(seed ScreenImage)
  Ingest(frame ScreenImage) (preview ScreenImage, done bool, err error)
  Result() ScreenImage

ClipboardImage（新）
  WritePNG(ctx, img ScreenImage) error

DraftSink（新，可选）
  AcceptDraft(ctx, img EncodedImage) error
```

`WindowInfo` 只含平台中立字段（稳定 ID 字符串、标题、DIP/物理边界、是否前台）；原生句柄留在适配器内。

### 4.2 Wails / Shell API（对前端）

```text
BeginCapture(mode, opts{delaySec})
BeginScroll(displayIndex, physRect)
ScrollTick() → previewDTO | status
EndScroll() → 将拼接结果写入当前覆盖层会话
CommitClipboard(dataB64, w, h)     // Enter
CommitDraft(dataB64, w, h)         // Ctrl+Enter → DraftSink
CancelOverlay / SaveOverlay / PinOverlay  // 既有语义保留
```

`ScreenshotService` 留在 shell 适配层：编排 shotcore + OverlayHost + 可选 DraftSink。

### 4.3 前端模块

| 模块 | 职责 |
| --- | --- |
| `frontend/src/shot/ScreenshotOverlay.vue` | 选区/标注/滚动 UI；外观保持 SwarmLink |
| `frontend/src/shot/PinWindow.vue` | 贴图 UI |
| `frontend/src/shot/composables/*` | 从超大 SFC 拆出的可测逻辑 |
| SwarmLink `ChatView` / events | 仅订阅 DraftSink 结果；不反向依赖 shot 内部 |

### 4.4 平台矩阵

| 能力 | Windows | macOS | Linux |
| --- | --- | --- | --- |
| 区域 / 多屏覆盖层 | ✅ | ✅ | ✅（X11；Wayland 维持不支持） |
| 延时 | ✅ | ✅ | ✅ |
| 焦点窗口 / 窗口列表 | ✅ | ✅ | ❌ `ErrUnsupported` + UI 禁用 |
| 手动滚动拼接 | ✅ | ✅ | ❌ 同上 |
| 剪贴板图 | ✅ | ✅ | ✅（尽力而为） |

---

## 5. 错误处理

| 场景 | 行为 |
| --- | --- |
| macOS 无屏幕录制权限 | 提示系统设置；不开启半残会话 |
| 延时中 Esc / 再按热键 | 取消倒计时，无残留 |
| 滚动无增量 / 到底 | 提示「没有新内容」；保留已拼接，可结束滚动 |
| 滚动中途失败 | 结束滚动会话；已有结果可选用或丢弃；覆盖层不崩 |
| Linux 不支持项 | 菜单禁用 + 原因文案 |
| 剪贴板写入失败 | toast；覆盖层保持，可改另存/发聊天 |
| 草稿超 512KB | 既有压缩阶梯；仍失败则提示并留在覆盖层 |
| 热键重入 | `IsCapturing` 门闩：忽略或先取消再开（与现行为一致并写测试） |

---

## 6. 测试策略（TDD）

### 6.1 原则

- 每个新行为：先写失败测试 → 确认失败原因是功能缺失 → 最小实现 → 保持全绿后重构。
- 默认 CI：纯逻辑与 fake 端口；真屏抓取标为 interactive / 手动，不挡合并。

### 6.2 优先用例

1. **ScrollStitcher**：合成竖向重叠帧 → 期望高度与像素；无重叠、反向、全同帧 → 明确错误或 done。
2. **延时调度**：假时钟下 N 秒后才开始捕获；取消后不再触发。
3. **出口分流**：`CommitClipboard` 只写剪贴板、不触发 DraftSink；`CommitDraft` 压缩并调用 DraftSink。
4. **端口降级**：Linux（或 fake）对窗口/滚动返回 `ErrUnsupported`。
5. **shotcore 隔离**：架构测试或包导入检查 —— shotcore 不得依赖聊天包。
6. **贴图 S4**：恢复列表序列化、剪贴板贴图校验（延续 `screenshot_pin_test.go` 风格）。
7. **前端**：滚动状态机与快捷键映射的单元测试；整页 Overlay e2e 不作为合并门禁。

### 6.3 完成定义

- S1–S4 行为符合本文 §3；Win/macOS 有书面手动验收清单。
- 相关 `go test` 全绿；新增行为均有「曾经失败过」的测试。
- Linux 不支持路径有 `ErrUnsupported` 断言。
- 无 snow-shot 源码拷贝进仓库。
- `frontend/src/shot` 与 `internal/shotcore` 无聊天依赖（可用静态检查证明）。

---

## 7. 许可与合规

- snow-shot 主体为 GPL-3.0-or-later：**禁止**复制其源码、或把其库链进 SwarmLink 二进制。
- 允许：阅读行为与文档、用独立测试夹具验证「看起来一样」的结果。
- 独立发布截屏 App 时，沿用 shotcore 自有实现与 SwarmLink 兼容的许可证策略（不在本期改许可证正文，但边界必须已干净）。

---

## 8. 风险与缓解

| 风险 | 缓解 |
| --- | --- |
| 滚动拼接在复杂页面误拼 | 保守阈值匹配；失败可结束并保留部分结果；自动滚另期 |
| `ScreenshotOverlay.vue` 过大难测 | S1/S3 拆 composable，行为测逻辑不测整页 |
| 多屏 DPI + 滚动选区 | 物理像素矩形贯穿端口；Win/macOS 分别验混合 DPI |
| 解耦中途半吊子 | 包导入红线测试从 S1 就加；DraftSink 可选 |
| 聊天用户习惯被「默认剪贴板」打断 | 工具栏文案/快捷键提示；Ctrl+Enter 醒目 |

---

## 9. 后续可能分期（不在本期计划内）

- S5 自动滚动拼接
- S6 OCR / 二维码
- S7 录屏导出
- S8 独立截屏 App shell（托盘、安装包、无聊天 DraftSink）

---

## 10. 目录布局（已选定）与计划阶段参数

**目录布局（已钉死）**：`adapters/screencap` 继续作为平台抓屏适配器，实现 `ports.ScreenCapturer`；`internal/shotcore` 编排会话、滚动拼接、剪贴板，并只依赖 `ports`（及标准库）。`adapters/wails` 的 `ScreenshotService` 依赖 shotcore + OverlayHost + 可选 DraftSink，不把业务逻辑堆回 service 文件。

以下数值留给 writing-plans 选定具体默认，但不改变行为语义：

- 延时可选秒数列表（候选：3 / 5 / 10；默认 5）。
- 滚动抓帧节拍与单次长图最大像素/内存上限（须有上限，防止 OOM）。
