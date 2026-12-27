<script setup lang="ts">
/**
 * 应用外壳：三栏 + 全局浮层。
 *
 *   左 = 联系人（含本人入口）  中 = 聊天  右 = 资料 / 传输
 *
 * 背景不再是「氛围层 + 毛玻璃」两层，而是 body 上的 mesh 光晕 + 中栏自己的
 * 网格点阵（见 style.css 与 ChatView.vue）。因此这里只负责一件事：
 * 三栏的栅格与降级。布局不做任何业务判断，跨栏联动全部走 store。
 */
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'

import ChatView from './views/ChatView.vue'
import ContactPanel from './components/ContactPanel.vue'
import SidePanel from './components/SidePanel.vue'
import UpdatePrompt from './components/UpdatePrompt.vue'
import ClosePrompt from './components/ClosePrompt.vue'
import SearchPanel from './views/SearchPanel.vue'
import SettingsDialog from './views/SettingsDialog.vue'
import ShareDialog from './views/ShareDialog.vue'
import ShortcutsHelp from './components/ShortcutsHelp.vue'
import { getApi, isMockMode } from './api'
import { installHotkeys, uninstallHotkeys } from './hotkeys/dispatcher'
import { useChatStore } from './stores/chat'
import { useGroupStore } from './stores/group'
import { useHotkeysStore } from './stores/hotkeys'
import { usePeersStore } from './stores/peers'
import { useTransferStore } from './stores/transfer'
import { useUiStore } from './stores/ui'
import { useUpdateStore } from './stores/update'
import { useAppearanceStore } from './stores/appearance'

const peers = usePeersStore()
const chat = useChatStore()
const transfers = useTransferStore()
const groups = useGroupStore()
const ui = useUiStore()
const update = useUpdateStore()
const appearance = useAppearanceStore()
const hotkeys = useHotkeysStore()

const mock = ref(false)

let timer: number | undefined

/** 窄轨右侧的一级页面（共享文件 / 设置 / 调试面板 / 文件传输）：保留 64px 窄轨，替换右侧会话列、聊天区与检查器 */
const inlinePage = computed(
  () => ui.panel === 'share' || ui.panel === 'settings' || ui.panel === 'debug' || ui.panel === 'transfers'
)

/** 设置 / 调试面板 / 文件传输合并为同一个内嵌页，通过页头三胶囊切换（组件不重挂载） */
const systemPage = computed(
  () => ui.panel === 'settings' || ui.panel === 'debug' || ui.panel === 'transfers'
)

const overlayMq = window.matchMedia('(max-width: 1180px)')
function onOverlayMqChange(e: MediaQueryListEvent): void {
  // 进入覆盖抽屉断点时自动收起，避免浮层突然弹出并盖住顶栏开关按钮
  if (e.matches) ui.closeSide()
}

onMounted(async () => {
  overlayMq.addEventListener('change', onOverlayMqChange)
  // 快捷键派发器先装上：它每次按键都从 store 现读键位，不缓存，
  // 因此「先装监听、后读配置」不会出现用错键位的问题。
  installHotkeys()

  // 先探测后端：决定用真实绑定还是降级到 mock，再拉数据
  await getApi()
  mock.value = isMockMode()

  await Promise.all([
    peers.refresh(),
    chat.loadConversations(),
    transfers.refresh(),
    groups.refresh(),
    // 更新状态主动拉一次：事件只在变化时推，而「下载在上次运行时就完成了、
    // 用户刚打开应用」这种情况不会有事件 —— 不拉就永远不弹框。
    // 失败静默：更新是附加能力，不能挡住启动。
    update.refresh().catch(() => {}),
    // 背景图要在首帧之后尽快贴上，否则用户会看到「先灰底、再跳到图片」。
    // 失败静默：没有背景图是正常状态，不是错误。
    appearance.load().catch(() => {}),
    // 快捷键配置：失败静默，读不到就用命令表里的默认键位。
    hotkeys.load().catch(() => {})
  ])

  // 节点目录的变化主体靠 peer:updated 事件推送，这里只做兜底轮询：
  // 「连接可用」与「连接质量（RTT）」这两类由会话层维护的状态没有单独事件源，
  // 需要周期性对账 —— 心跳每轮都会更新 RTT，事件却只在建连/断连时发一次。
  timer = window.setInterval(() => {
    void peers.refresh()
  }, 3000)
})

/**
 * 把「用户正在看哪个会话」告诉 Go。
 *
 * 提示决策靠它区分「正看着这个会话来消息（不打扰）」与「别的会话来消息
 * （响铃 + 闪烁）」—— 只有前端知道用户在看哪个会话，窗口焦点 Go 侧自己能读。
 *
 * 用 watch 而不是在 open() 里调用：切会话的路径不止一条（点联系人、点会话
 * 列表、对方先开口自动建会话），挂在状态变化上就不会漏。
 * 上报失败只当没发生：提示是附加能力，绝不能影响聊天本身。
 */
watch(
  () => chat.activeConvId,
  async (convId) => {
    try {
      const api = await getApi()
      await api.setActiveConversation(convId ?? '')
    } catch {
      /* 忽略：没有托盘/提示决策的环境（浏览器 mock）也会走到这里 */
    }
  },
  { immediate: true }
)

onUnmounted(() => {
  overlayMq.removeEventListener('change', onOverlayMqChange)
  if (timer) window.clearInterval(timer)
  uninstallHotkeys()
})
</script>

<template>
  <div
    class="app"
    :class="{ 'side-closed': !ui.sideOpen, 'inline-page-mode': inlinePage }"
  >
    <ContactPanel :mock="mock" />
    <ChatView v-show="!inlinePage" />
    <!-- v-show 保留组件内部滚动与页签状态；.side-closed 负责把栅格第三轨一并去掉 -->
    <SidePanel v-show="ui.sideOpen && !inlinePage" class="inspector" />

    <!-- 共享文件（B9）与「设置 / 调试面板 / 文件传输」合并壳（B3/B10）都是窄轨右侧的一级页面：
         保留 64px 窄轨、隐藏会话列与检查器，右侧整片替换（v-show 保留聊天草稿与滚动位置）。 -->
    <ShareDialog v-if="ui.panel === 'share'" />
    <SettingsDialog v-else-if="systemPage" />

    <Transition name="toast">
      <div v-if="ui.toast" class="toast">{{ ui.toast }}</div>
    </Transition>

  </div>

  <!-- 搜索聊天记录仍是独立弹框：它需要带一个初始关键词压在当前页面之上。 -->
  <SearchPanel v-if="ui.panel === 'search'" />

  <!-- 更新确认框与其它弹层【并列】而不是二选一：它由后端状态驱动（下载完成），
       而不是由 ui.panel 驱动；用户正在设置页里也可能收到它。 -->
  <UpdatePrompt />

  <!-- 关闭询问：由窗口关闭钩子经事件驱动，同样与 ui.panel 无关。 -->
  <ClosePrompt />

  <!-- 快捷键一览（Ctrl+/）：随时可开、Esc 即走，因此与弹层并列。 -->
  <ShortcutsHelp />
</template>

<style scoped>
/* 方案 B 四栏布局：左栏（64 窄轨 + --list-w 会话列）+ 弹性聊天区 + 360 检查器。
   ContactPanel 作为整体占第 1 轨、ChatView 占第 2 轨、SidePanel 占第 3 轨 ——
   不用 :nth-child 定位，后续弹层增删不会错位。 */
.app {
  display: grid;
  grid-template-columns: var(--rail-w) minmax(0, 1fr) var(--side-w);
  height: 100%;
  overflow: hidden;
}

.app.side-closed {
  grid-template-columns: var(--rail-w) minmax(0, 1fr);
}

.inspector {
  min-width: 0;
}

/* A-R1（≤1180）：检查器不再挤占聊天栅格，改为右侧覆盖抽屉；
   会话列收窄到 252px（左栏合计 64 + 252 = 316px）。默认 1180 窗口也走这一档，
   ui.sideOpen 初始为 false，由聊天区顶栏「详情与传输」按钮按需唤出。 */
@media (max-width: 1180px) {
  .app,
  .app.side-closed {
    --list-w: 252px;
    grid-template-columns: var(--rail-w) minmax(0, 1fr);
  }

  .app .inspector {
    position: fixed;
    top: 0;
    right: 0;
    bottom: 0;
    z-index: 60;
    width: min(var(--inspector-overlay-w), calc(100vw - 72px));
    box-shadow: var(--shadow-lg);
  }
}

/* A-R2（≤940）：会话列再收窄到 232px（左栏合计 296px）；覆盖抽屉仍在原处，
   入口仍是聊天区顶栏的「详情与传输」按钮。 */
@media (max-width: 940px) {
  .app,
  .app.side-closed {
    --list-w: 232px;
    grid-template-columns: var(--rail-w) minmax(0, 1fr);
  }

  .app .inspector {
    width: min(340px, calc(100vw - 64px));
  }
}

/* 窄轨右侧一级页模式（共享 / 设置 / 调试 / 传输，覆盖上面所有断点的三栏设置）：
   只留 64px 窄轨 + 一级页主体，隐藏会话列与检查器。 */
.app.inline-page-mode,
.app.inline-page-mode.side-closed {
  grid-template-columns: var(--nav-w) minmax(0, 1fr);
}

.app.inline-page-mode :deep(.rail) {
  grid-template-columns: var(--nav-w);
}

.app.inline-page-mode :deep(.session-col) {
  display: none;
}

.app.inline-page-mode :deep(.inspector) {
  display: none;
}



/* 轻提示只负责进出场动画；外观在 style.css 的 .toast 里（全局只此一份） */
.toast-enter-active,
.toast-leave-active {
  transition: opacity var(--dur-3) var(--ease), transform var(--dur-3) var(--ease);
}

.toast-enter-from,
.toast-leave-to {
  opacity: 0;
  transform: translateX(-50%) translateY(8px);
}
</style>
