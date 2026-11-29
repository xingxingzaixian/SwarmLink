/**
 * 生成绑定的【唯一】接触点。
 *
 * 生成命令（需要在仓库根目录执行）：
 *
 *   wails3 generate bindings -f "-tags wails" -clean=true -ts -i .
 *
 * ⚠ `-ts` 与 `-i` 不能省：漏掉它们会把已入库的 `.ts` 绑定整批换成 `.js`
 * （`frontend/bindings/` 会变成一堆 JS，前端 import 全部失效）。生成后
 * 用 `git status --short -- frontend/bindings` 核对只出现预期文件。
 *
 * 产物在 frontend/bindings/ 下（已提交入库，因此前端可以脱离 Go 工具链构建）。
 * 若生成目录结构变化，只需要改本文件的 import 路径。
 *
 * 注意：绑定被【静态】导入，这样 Vite 会连同 @wailsio/runtime 一起打包；
 * 若改用运行时动态 import，产物里的相对路径会在打包后失效。
 * 「不在 Wails 宿主里」的情况由 backendAvailable() 探测并降级到 mock。
 *
 * ---------------------------------------------------------------------------
 * 为什么这里有一层 normalize：
 *
 * Go 的 slice 字段（`[]string`、`[]PeerDTO` …）在绑定生成时会被标成
 * `T[] | null` —— 因为 Go 的 nil slice 序列化成 JSON null，生成器无法区分
 * 「空集合」与「没有值」。但 UI 侧把 null 当空数组处理才是正确语义
 * （「没有发现的节点」和「列表为空」是同一件事）。
 *
 * 因此这里统一在边界处收敛 null，让 stores / 组件只面对非空数组，
 * 免去每一处渲染都要写 `v-for="x in (list || [])"`。
 * ---------------------------------------------------------------------------
 */
import {
  ChatService,
  DownloadPageService,
  GroupService,
  NotifyService,
  PeerService,
  SearchService,
  ServerService,
  SettingsService,
  ShareService,
  ShortcutService,
  TransferService,
  UpdateService,
  AppearanceService,
  ScreenshotService
} from '../../bindings/github.com/swarmlink/swarmlink/internal/adapters/wails/index.js'
import type {
  DiagnosticsDTO,
  DownloadPageDTO,
  GroupDTO,
  QuotaDTO,
  SelfCheckDTO,
  ServerStatusDTO,
  SettingsDTO,
  ShareDTO,
  ShortcutsDTO,
  TokenStateDTO,
  UpdateStateDTO
} from '../../bindings/github.com/swarmlink/swarmlink/internal/adapters/wails/models.js'

import type {
  Diagnostics,
  DiscoveryState,
  DownloadPage,
  Group,
  SelfCheck,
  ServerQuota,
  ServerStatus,
  Settings,
  Share,
  ShortcutsSnapshot,
  SwarmApi,
  TokenState,
  UpdateState
} from './types'

/** 把绑定的可空数组收敛成空数组。 */
function list<T>(v: T[] | null | undefined): T[] {
  return v ?? []
}

function toSettings(s: SettingsDTO): Settings {
  return {
    ...s,
    allowInterfaces: list(s.allowInterfaces),
    denyInterfaces: list(s.denyInterfaces),
    seeds: list(s.seeds),
    serverDiscoverAddrs: list(s.serverDiscoverAddrs)
  }
}

function toGroup(g: GroupDTO): Group {
  return { ...g, members: list(g.members) }
}

/**
 * 生成的绑定把 discoveryState 声明成 string（Go 侧是 string 类型的命名常量）。
 *
 * 收敛到联合类型时，未知值一律当 limited：状态灯宁可少报一条通路，
 * 也不能把没见过的状态画成绿色。
 */
function toDiscoveryState(v: string): DiscoveryState {
  return v === 'live' || v === 'partial' ? v : 'limited'
}

function toDiagnostics(d: DiagnosticsDTO): Diagnostics {
  return {
    ...d,
    seedDetails: list(d.seedDetails),
    interfaceSummary: list(d.interfaceSummary),
    discoveryState: toDiscoveryState(d.discoveryState)
  }
}

function toSelfCheck(s: SelfCheckDTO): SelfCheck {
  return { ...s, seeds: list(s.seeds) }
}

/**
 * 服务端状态没有空集合字段，但把转换留在这里而不是在组件里 `as`：
 * 生成类型换成嵌套对象时，只有这一处需要改。
 */
function toServerStatus(s: ServerStatusDTO): ServerStatus {
  return { ...s }
}

function toServerQuota(q: QuotaDTO): ServerQuota {
  return { ...q }
}

function toShare(s: ShareDTO): Share {
  return { ...s, visibility: { ...s.visibility, allowed: list(s.visibility?.allowed) } }
}

/**
 * 绑定里的 map 与 slice 都可能是 null（Go 的 nil），统一收敛成空值。
 * 前端拿到的一定是「空集合」而不是 null —— 否则每处渲染都要写 `?? {}`。
 */
function toShortcuts(s: ShortcutsDTO): ShortcutsSnapshot {
  // 生成绑定的 map 值是 `string | undefined`（Go 的零值可能被编码成 null），
  // 这里收敛成「一定是字符串」—— 下游拿到的键位不该还要判空。
  const overrides: Record<string, string> = {}
  for (const [id, accel] of Object.entries(s.overrides ?? {})) {
    if (typeof accel === 'string') overrides[id] = accel
  }
  return { overrides, global: list(s.global) }
}

function toUpdateState(s: UpdateStateDTO): UpdateState {
  return { ...s, higherPeers: list(s.higherPeers) }
}

function toDownloadPage(s: DownloadPageDTO): DownloadPage {
  return { ...s, urls: list(s.urls) }
}

/** 真实后端实现（由 Wails 生成的服务绑定驱动）。 */
export const realApi: SwarmApi = {
  getSettings: async () => toSettings(await SettingsService.Get()),
  saveSettings: async (s) => list(await SettingsService.Save(s)),
  listInterfaces: async () => list(await SettingsService.ListInterfaces()),
  downloadDir: async () => SettingsService.DownloadDir(),
  runSelfCheck: async () => toSelfCheck(await SettingsService.RunSelfCheck()),

  serverStatus: async () => toServerStatus(await ServerService.Status()),
  serverUsage: async () => toServerQuota(await ServerService.Usage()),

  setServerToken: async (token: string) => {
    await ServerService.SetToken(token)
  },
  clearServerToken: async () => {
    await ServerService.ClearToken()
  },
  serverTokenState: async (): Promise<TokenState> => {
    const s: TokenStateDTO = await ServerService.TokenState()
    return { stored: s.stored, envSet: s.envSet }
  },
  testSeed: async (addr) => SettingsService.TestSeed(addr),

  readShortcuts: async () => toShortcuts(await ShortcutService.Get()),
  applyShortcuts: async (overrides) => toShortcuts(await ShortcutService.Apply(overrides)),
  resetShortcuts: async () => toShortcuts(await ShortcutService.Reset()),

  getBackground: async () => AppearanceService.Get(),
  saveBackground: async (dataBase64, ext) => AppearanceService.Save(dataBase64, ext),
  clearBackground: async () => AppearanceService.Clear(),
  setBackgroundLook: async (dim, blur) => AppearanceService.SetLook(dim, blur),
  setActiveConversation: async (convId) => {
    await NotifyService.SetActiveConversation(convId)
  },
  sendMessage: async (peerId, text) => ChatService.SendMessage(peerId, text),
  history: async (peerId, limit, before) => list(await ChatService.History(peerId, limit, before)),
  conversations: async () => list(await ChatService.Conversations()),
  sendImage: async (peerId, path) => ChatService.SendImage(peerId, path),
  sendImageBytes: async (peerId, name, dataB64) =>
    ChatService.SendImageBytes(peerId, name, dataB64),
  saveImage: async (msgId, destPath) => {
    await ChatService.SaveImage(msgId, destPath)
  },
  sendFileMessage: async (peerId, jobId, fileName) =>
    ChatService.SendFileMessage(peerId, jobId, fileName),
  sendFolderMessage: async (peerId, batchId, folderName, fileCount, totalSize, skipped) =>
    ChatService.SendFolderMessage(peerId, batchId, folderName, fileCount, totalSize, skipped),

  clearConversation: async (convId) => {
    await ChatService.ClearConversation(convId)
  },
  restoreConversation: async (convId) => {
    await ChatService.RestoreConversation(convId)
  },
  clearedAt: async (convId) => ChatService.ClearedAt(convId),

  searchHistory: async (text, convIds, limit, beforeMsgId) =>
    list(await SearchService.Search(text, convIds, limit, beforeMsgId)),
  jumpContext: async (convId, msgId, before, after) =>
    list(await SearchService.JumpContext(convId, msgId, before, after)),

  sendFile: async (peerId, path) => TransferService.SendFile(peerId, path),
  sendFolder: async (peerId, path) => TransferService.SendFolder(peerId, path),
  sendFolderTo: async (peerIds, path) => TransferService.SendFolderTo(peerIds, path),
  transfers: async () => list(await TransferService.List()),
  batchJobs: async (batchId) => list(await TransferService.ListBatch(batchId)),
  cancelBatch: async (batchId) => TransferService.CancelBatch(batchId),
  revealFile: async (path) => {
    await TransferService.Reveal(path)
  },
  clearTransfers: async () => TransferService.ClearFinished(),
  cancelTransfer: async (jobId) => TransferService.CancelTransfer(jobId),
  retryTransfer: async (jobId) => TransferService.RetryTransfer(jobId),
  pauseTransfer: async (jobId) => TransferService.PauseTransfer(jobId),
  resumeTransfer: async (jobId) => TransferService.ResumeTransfer(jobId),

  self: async () => PeerService.Self(),
  peerList: async () => list(await PeerService.List()),
  removePeer: async (nodeId) => PeerService.Remove(nodeId),
  diagnostics: async () => toDiagnostics(await PeerService.Diagnostics()),

  groupList: async () => list(await GroupService.List()).map(toGroup),
  groupCreate: async (name, memberIds) => toGroup(await GroupService.Create(name, memberIds)),
  groupAddMember: async (groupId, memberId) =>
    toGroup(await GroupService.AddMember(groupId, memberId)),
  groupRemoveMember: async (groupId, memberId) =>
    toGroup(await GroupService.RemoveMember(groupId, memberId)),
  groupLeave: async (groupId) => toGroup(await GroupService.Leave(groupId)),
  groupRename: async (groupId, name) => toGroup(await GroupService.Rename(groupId, name)),
  groupDissolve: async (groupId) => toGroup(await GroupService.Dissolve(groupId)),
  groupSendMessage: async (groupId, text) => GroupService.SendMessage(groupId, text),
  groupHistory: async (groupId, limit, before) =>
    list(await GroupService.History(groupId, limit, before)),
  groupSendImage: async (groupId, path) => GroupService.SendImage(groupId, path),
  groupSendImageBytes: async (groupId, name, dataB64) =>
    GroupService.SendImageBytes(groupId, name, dataB64),
  groupSendFile: async (groupId, jobId, fileName) =>
    GroupService.SendFile(groupId, jobId, fileName),
  groupSendFolder: async (groupId, batchId, folderName, fileCount, totalSize, skipped) =>
    GroupService.SendFolder(groupId, batchId, folderName, fileCount, totalSize, skipped),

  shareList: async () => list(await ShareService.List()).map(toShare),
  sharePublish: async (rootPath, name, visType, allowed) =>
    toShare(await ShareService.Publish(rootPath, name, visType, allowed)),
  shareUnpublish: async (shareId) => {
    await ShareService.Unpublish(shareId)
  },
  shareSetVisibility: async (shareId, visType, allowed) =>
    toShare(await ShareService.SetVisibility(shareId, visType, allowed)),
  shareRefresh: async (shareId) => toShare(await ShareService.Refresh(shareId)),
  shareBrowse: async (shareId) => list(await ShareService.Browse(shareId)),
  shareDownload: async (shareId, paths) => {
    const res = await ShareService.Download(shareId, paths)
    return { ...res, rejected: list(res.rejected) }
  },
  shareHost: async (shareId, path) => ShareService.HostFile(shareId, path),
  shareUnhost: async (shareId, path) => {
    await ShareService.UnhostFile(shareId, path)
  },
  hostingUsage: async () => ShareService.HostingUsage(),

  getUpdateState: async () => toUpdateState(await UpdateService.GetState()),
  checkUpdateNow: async () => toUpdateState(await UpdateService.CheckNow()),
  applyUpdateNow: async () => toUpdateState(await UpdateService.ApplyNow()),
  scheduleUpdate: async (atMillis) => toUpdateState(await UpdateService.Schedule(atMillis)),
  snoozeUpdate: async () => toUpdateState(await UpdateService.Snooze()),
  cancelUpdate: async () => toUpdateState(await UpdateService.Cancel()),

  getDownloadPage: async () => toDownloadPage(await DownloadPageService.Status()),
  openDownloadPage: async () => {
    await DownloadPageService.Open()
  },

  resolveClose: async (action) => {
    await NotifyService.ResolveClose(action)
  },

  beginCapture: async (mode, delaySec = 0) => {
    // Wails 生成的模型把数组标成可空（Go 侧的 nil slice），
    // 这里收口成「不会是 null 的数组」：调用方拿到的 displays 一定是数组。
    const s = await ScreenshotService.BeginCapture(mode, delaySec ?? 0)
    return { displays: s.displays ?? [] }
  },
  beginCaptureDisplay: async (mode, displayIndex, delaySec = 0) => {
    const s = await ScreenshotService.BeginCaptureDisplay(mode, displayIndex, delaySec ?? 0)
    return { displays: s.displays ?? [] }
  },
  beginCaptureFocusedWindow: async (mode, delaySec = 0) => {
    const s = await ScreenshotService.BeginCaptureFocusedWindow(mode, delaySec ?? 0)
    return { displays: s.displays ?? [] }
  },
  getOverlayImage: async (index) => ScreenshotService.GetOverlayImage(index),
  overlayReady: async (index) => {
    await ScreenshotService.OverlayReady(index)
  },
  focusOverlay: async (index) => {
    await ScreenshotService.FocusOverlay(index)
  },
  commitOverlay: async (dataB64, width, height) => {
    await ScreenshotService.CommitClipboard(dataB64, width, height)
  },
  commitClipboard: async (dataB64, width, height) => {
    await ScreenshotService.CommitClipboard(dataB64, width, height)
  },
  commitDraft: async (dataB64, width, height) => {
    await ScreenshotService.CommitDraft(dataB64, width, height)
  },
  cancelOverlay: async () => {
    await ScreenshotService.CancelOverlay()
  },
  beginScroll: async (displayIndex, x, y, w, h) => {
    await ScreenshotService.BeginScroll(displayIndex, x, y, w, h)
  },
  scrollTick: async () => ScreenshotService.ScrollTick(),
  endScroll: async () => ScreenshotService.EndScroll(),
  cancelScroll: async () => {
    await ScreenshotService.CancelScroll()
  },
  hoverWindow: async (displayIndex, x, y) => {
    const svc = ScreenshotService as any
    if (typeof svc.HoverWindow === 'function') return svc.HoverWindow(displayIndex, x, y)
    return { found: false, x: 0, y: 0, w: 0, h: 0 }
  },
  saveOverlay: async (dataB64, destPath) => {
    await ScreenshotService.SaveOverlay(dataB64, destPath)
  },
  pinOverlay: async (displayIndex, dataB64, width, height, offX, offY) =>
    ScreenshotService.PinOverlay(displayIndex, dataB64, width, height, offX, offY),
  pinBytes: async (dataB64, width, height, x, y) =>
    ScreenshotService.PinBytes(dataB64, width, height, x, y),
  listClosedPins: async () => (await ScreenshotService.ListClosedPins()) ?? [],
  restoreClosedPin: async (index) => ScreenshotService.RestoreClosedPin(index),
  getPinImage: async (id) => ScreenshotService.GetPinImage(id),
  closePin: async (id) => {
    await ScreenshotService.ClosePin(id)
  },
  sendScreenshotDraft: async (kind, convID, name, mime, width, height, dataB64) =>
    ScreenshotService.SendDraft(kind, convID, name, mime, width, height, dataB64)
}

/**
 * 探测后端是否真的在。
 *
 * 生成的绑定在普通浏览器里调用会抛错（没有 Wails runtime），
 * 因此用一次最轻量的调用做探测，据此决定是否降级到 mock。
 * 只在启动时执行一次。
 */
export async function backendAvailable(): Promise<boolean> {
  try {
    await SettingsService.Get()
    return true
  } catch {
    return false
  }
}
