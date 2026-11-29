# Snow Shot 截屏迁移 — 手动验收清单（Win / macOS）

对照规格 `docs/superpowers/specs/2026-11-29-snowshot-screenshot-migration-design.md` 与实现计划同目录下的 plan。

## S1 采集

- [ ] **区域截图**：框选 → 标注 → Enter → 剪贴板有图；覆盖层关闭。
- [ ] **延时**：选 3/5/10 秒 → 倒计时后出现覆盖层；倒计时中 Esc/取消可中止。
- [ ] **当前显示器**：工具栏「整屏」按钮 → 覆盖层打开且选区已铺满该屏。
- [ ] **焦点窗口**：若平台支持则选区贴合焦点窗；不支持时有明确提示（非崩溃）。
- [ ] **滚动长截图**（非 Linux）：框选可滚区域 → 点滚动 → 下层滚轮 → toast 高度增加 → Enter 完成 → 可继续标注 → Enter 复制。
- [ ] **滚动无增量**：停滚后有「没有新内容」提示；Esc 可取消滚动保留原底图。
- [ ] **Linux**：滚动入口隐藏；焦点窗口入口提示不支持。

## S2 出口

- [ ] Enter /「完成」→ **仅剪贴板**，不进聊天草稿。
- [ ] Ctrl+Enter /「发到聊天」→ 草稿出现在输入框上方。
- [ ] 另存为 PNG；贴图 F3 留在桌面。

## S3 标注

- [ ] 矩形 / 椭圆 / 箭头 / 线 / 笔 / 高亮 / 文字 / 序号 / 马赛克可用。
- [ ] **模糊 (B)**：框选区域导出后仍模糊（剪贴板 PNG）。
- [ ] 撤销 / 重做；取色复制 hex。

## S4 贴图

- [ ] 贴图可拖移、滚轮缩放、Esc 关闭、另存为。
- [ ] 关闭后主窗「恢复贴图」可重新打开最近一张。

## 回归

- [ ] 多屏：各屏覆盖层独立；焦点在正确屏。
- [ ] hide_window 截完主窗恢复；keep_window 不抢前台。
- [ ] 热键重入：截屏进行中再按截屏热键不搅乱选区。

## 建议暂存（人提交，勿自动 commit）

- `internal/shotcore/**`
- `internal/adapters/wails/screenshot_*.go`
- `internal/adapters/screencap/**` / `clipimage/**`（若有改动）
- `frontend/src/shot/**`
- `frontend/src/api/{types,bindings,mock}.ts`
- `frontend/src/views/ChatView.vue`
- `frontend/src/components/Icon.vue`
- `frontend/src/main.ts`
- `frontend/bindings/**`
- 本验收清单与 design/plan 文档
