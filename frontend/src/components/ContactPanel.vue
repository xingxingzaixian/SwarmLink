<script setup lang="ts">
/**
 * 左栏：联系人 / 群组。
 *
 * 顶部用「联系人 / 群组」两个图标页签切换，而不是把二者纵向堆在一起：
 * 它们不是同一类条目（人 vs 会话容器），混排时用户得自己找分隔线。
 *
 * 联系人页签内部仍分「在线 / 离线」两段 —— 这个分组不是为了好看：
 * 本项目里「在线」由 UDP announce 维护，「已连接」由 TCP 会话维护，
 * 两者可以不一致（ADR-009）。把能立刻发消息的人聚在上面，
 * 用户就不用自己判断哪个绿点算数。
 */
import { computed, onBeforeUnmount, ref, watch } from 'vue'

import Avatar from './Avatar.vue'
import Icon from './Icon.vue'
import Modal from './Modal.vue'
import { directConvId, isGroupId } from '../api/ids'
import type { Group, Peer } from '../api/types'
import { useChatStore } from '../stores/chat'
import { useGroupStore } from '../stores/group'
import { useHotkeysStore } from '../stores/hotkeys'
import { reachable, usePeersStore } from '../stores/peers'
import { useTransferStore } from '../stores/transfer'
import { useUiStore } from '../stores/ui'
import { listTime } from '../utils/format'
import { previewText } from '../utils/message'

defineProps<{ mock?: boolean }>()

const peers = usePeersStore()
const chat = useChatStore()
const groups = useGroupStore()
const transfers = useTransferStore()
const ui = useUiStore()
const hotkeys = useHotkeysStore()

const query = ref('')
const menuOpen = ref(false)
const showCreate = ref(false)

/** 搜索框的 DOM 引用：Ctrl+F 要能把焦点送到这里（见 ui.searchFocusTick）。 */
const searchEl = ref<HTMLInputElement | null>(null)

/**
 * 「把焦点送过来」的请求。
 *
 * 用计数器而不是布尔：连续按两次 Ctrl+F 时，布尔值第二次不变就没有反应
 * （用户以为按键失效，其实焦点早就在框里或者被别的层抢走了，再按一次
 * 应该重新抢回来）。
 */
watch(
  () => ui.searchFocusTick,
  () => {
    searchEl.value?.focus()
    searchEl.value?.select()
  }
)

const groupName = ref('')
const memberIds = ref<string[]>([])
const creating = ref(false)
const createError = ref('')

// 移除节点（只在本机生效；二次确认后再调后端）
const removing = ref<Peer | null>(null)
const removeBusy = ref(false)
const removeError = ref('')

// ---------------------------------------------------------------- 检索

const q = computed(() => query.value.trim().toLowerCase())

const matchedGroups = computed(() =>
  q.value ? groups.groups.filter((g) => g.name.toLowerCase().includes(q.value)) : groups.groups
)

function matchPeer(p: Peer): boolean {
  return (
    p.displayName.toLowerCase().includes(q.value) ||
    p.nodeId.toLowerCase().includes(q.value) ||
    p.lastAddr.toLowerCase().includes(q.value)
  )
}

const searching = computed(() => q.value.length > 0)
const searchedPeers = computed(() => peers.peers.filter(matchPeer))
const onlinePeers = computed(() => (searching.value ? searchedPeers.value : peers.onlinePeers))
const offlinePeers = computed(() => (searching.value ? [] : peers.offlinePeers))

/** 视图标签：联系人与群组分开，一个列表里不再混排两种不同性质的条目。 */
const tab = ref<'contacts' | 'groups'>('contacts')

/** 标签计数：联系人用全部节点数（与「在线 + 离线」两段之和一致），群组用群数。 */
const contactsCount = computed(() => peers.peers.length)

/** 搜索命中按标签各自判断：在联系人页搜不到群名，不该在联系人页报错。 */
const noPeerMatch = computed(() => searching.value && !searchedPeers.value.length)
const noGroupMatch = computed(() => searching.value && !matchedGroups.value.length)

/** 联系人页空态：用 ready 而不是 !loading，否则 3 秒一次的轮询会让空态反复闪。 */
const noPeers = computed(() => peers.ready && !peers.peers.length)

const searchPlaceholder = computed(() =>
  tab.value === 'groups' ? '搜索群组…' : '搜索会话 / 节点…'
)

/**
 * 打开「搜索聊天记录」弹层，带上当前关键词。
 *
 * 顶部这个输入框的本职是筛联系人，但用户想找的往往是「某句话」而不是「某个人」：
 * 在联系人里搜不到时，回车（或点右侧那颗按钮）直接去聊天记录里搜是最短的出口，
 * 与 Ctrl+K 等价（都是 ui.openSearch）。
 */
function openHistorySearch(): void {
  ui.openSearch(query.value)
}

// ---------------------------------------------------------------- 行数据

function peerConvId(p: Peer): string {
  return directConvId(peers.self?.nodeId ?? '', p.nodeId)
}

function isActive(convId: string): boolean {
  return chat.activeConvId === convId
}

/**
 * 悬停提示里补一行对端版本。
 *
 * 只放 title 而不是加到列表行上：版本号是排障信息（「为什么这台没跟着升级」），
 * 平时看一眼的价值远不如它占的那一行宽度。旧版本客户端没有这个字段，直接省略。
 */
function peerTitle(p: Peer): string {
  const parts = [
    `NodeID ${p.nodeId}`,
    `地址 ${p.lastAddr || '未知'}`,
    `子网 ${p.subnet || '未知'}`
  ]
  if (p.appVersion) parts.push(`版本 v${p.appVersion}`)
  return parts.join('\n')
}

/** 有消息就显示消息，没有就显示地址 —— 空列表里「什么都没有」最没用。 */
function peerSub(p: Peer): string {
  const m = chat.previewOf(peerConvId(p))
  // 不能直接透 m.content：文件/图片消息的 content 是 JSON 信封，
  // 透出去左栏就是一段「{"job_id":"01a0ed92-…」的裸 JSON。
  if (m) return previewText(m)
  return p.lastAddr || '尚未通信'
}

function groupSub(g: Group): string {
  const m = chat.previewOf(g.groupId)
  if (m) return previewText(m)
  return `${groups.onlineCount(g)}/${groups.memberCount(g)} 人在线`
}

function when(convId: string, fallback: number): string {
  return listTime(chat.previewOf(convId)?.sentAt ?? fallback)
}

function openPeer(p: Peer): void {
  void chat.openPeer(p.nodeId, p.displayName)
}

function openGroup(g: Group): void {
  void chat.openPeer(g.groupId, g.name)
}

/** 窄轨「聊天」：关掉共享等一级页面，切回会话列表（B8/B9 一级页靠窄轨往返）。 */
function goChat(): void {
  ui.closePanel()
  tab.value = 'contacts'
}

/** 窄轨「共享」：进入共享文件一级页；已在共享页时再点一次返回聊天。 */
function toggleSharePage(): void {
  if (ui.panel === 'share') ui.closePanel()
  else ui.openPanel('share')
}

/** 窄轨「传输」：进入传输一级页（保留窄轨，只替换右侧）；已在传输页时再点返回聊天。 */
function toggleTransferPage(): void {
  if (ui.panel === 'transfers') ui.closePanel()
  else ui.openPanel('transfers')
}

/** 窄轨「设置」：进入设置一级内嵌页（含调试面板 / 文件传输页签）；已在设置或调试页时再点返回聊天。 */
function toggleSettingsPage(): void {
  if (ui.panel === 'settings' || ui.panel === 'debug') ui.closePanel()
  else ui.openPanel('settings')
}

// ---------------------------------------------------------------- 建群

watch(showCreate, (v) => {
  if (!v) {
    groupName.value = ''
    memberIds.value = []
    createError.value = ''
  }
})

async function submitCreate(): Promise<void> {
  const name = groupName.value.trim()
  if (!name) {
    createError.value = '请填写群名称'
    return
  }
  creating.value = true
  createError.value = ''
  try {
    const g = await groups.create(name, memberIds.value)
    showCreate.value = false
    tab.value = 'groups'
    await chat.loadConversations()
    void chat.openPeer(g.groupId, g.name)
  } catch (e: any) {
    createError.value = String(e?.message ?? e)
  } finally {
    creating.value = false
  }
}

// ---------------------------------------------------------------- 移除节点

function askRemove(p: Peer): void {
  removing.value = p
  removeError.value = ''
}

/**
 * 确认移除。
 *
 * 三条边界与后端一致，也写在弹窗文案里（避免用户以为「删了就彻底断了」）：
 * 只在本机生效、不是拉黑、对方再次被验证到会自动回到列表。
 */
async function confirmRemove(): Promise<void> {
  const p = removing.value
  if (!p) return
  removeBusy.value = true
  removeError.value = ''
  try {
    await peers.remove(p.nodeId)
    // 只在弹窗仍是这个节点时才关闭：用户可能在等待期间关掉弹窗、又对另一个节点点了移除，
    // 无条件清空会把那个新弹窗一起关掉。
    if (removing.value?.nodeId === p.nodeId) removing.value = null
  } catch (e: any) {
    removeError.value = String(e?.message ?? e)
    return
  } finally {
    removeBusy.value = false
  }

  // 重算会话状态：删的若正是当前会话，右侧不该继续显示它。
  // 单独收尾而不是放进上面的 try：它失败与「移除失败」是两回事，不能混进同一个错误通道。
  try {
    await chat.loadConversations()
  } catch {
    // 忽略：会话状态是一次可重算的投影，失败不该影响移除这个已完成的动作
  }
}

// ---------------------------------------------------------------- 本人菜单

function toggleMenu(): void {
  menuOpen.value = !menuOpen.value
}

function pick(kind: 'settings' | 'debug' | 'transfers' | 'share' | 'search'): void {
  menuOpen.value = false
  // 从菜单进来是「从头找」：用空关键词。带着左栏那个筛选词会让人莫名其妙地
  // 只搜到一小撮结果（而左栏输入框的回车走的才是「拿我刚打的词去找」）。
  if (kind === 'search') ui.openSearch('')
  else ui.openPanel(kind)
}

/** 点击别处收起菜单。用 capture 是为了在行点击之前就拿到事件。 */
function onDocClick(e: MouseEvent): void {
  const el = e.target as HTMLElement | null
  if (!el?.closest('.self-bar, .self-menu, .self-avatar-btn')) menuOpen.value = false
}

watch(menuOpen, (open) => {
  if (open) document.addEventListener('click', onDocClick, true)
  else document.removeEventListener('click', onDocClick, true)
})

onBeforeUnmount(() => document.removeEventListener('click', onDocClick, true))

const self = computed(() => peers.self)

/** 窄轨主题按钮：文案直接显示「下一次点击会切到哪」，与顶栏原三态循环同规则。 */
const themeLabel = computed(() =>
  ui.theme === 'dark' ? '浅色' : ui.theme === 'light' ? '跟随' : '深色'
)
const themeIcon = computed(() =>
  ui.theme === 'dark' ? 'sun' : ui.theme === 'light' ? 'moon' : 'monitor'
)
const themeTitle = computed(() =>
  ui.theme === 'dark'
    ? '切换到浅色主题'
    : ui.theme === 'light'
      ? '切换到跟随系统主题'
      : '切换到深色主题'
)

/**
 * 状态条上的节点数：用 reachable（正在广播或已连接）而不是在线数。
 *
 * 与列表的「在线」分组同一口径 —— 两处用不同判据时，用户会看到
 * 「右上写着 3 NODES 但列表里只有 1 个在线」，那种不一致最难解释。
 */
const reachableCount = computed(() => peers.peers.filter(reachable).length)

// ---------------------------------------------------------------- 发现状态灯

/**
 * 顶部状态灯：把「同网段通不通」和「跨网段通不通」分开说（规格 1.2）。
 *
 * 数字全部来自后端 `PeerService.Diagnostics()`，这里【不自己数】：
 * 诊断面板、状态灯、部署自检三处展示的是同一组事实，组件里各算一遍
 * 迟早会出现「灯说 2 个，诊断面板说 3 个」这种没法解释的分歧。
 *
 * 两类数字的口径差异必须记住：
 *   - sameSubnetPeers 只统计广播/组播来源（同网段邻居）；
 *   - peersOnline 还包含经种子学到的跨网段节点 —— 所以「在线 4 / 同网段 2」
 *     不是 bug，而是跨网段正常工作的样子。
 */
const light = computed<'live' | 'partial' | 'limited'>(() => {
  // 首次刷新落地前没有 diag：退回「有没有邻居」这一条判据，
  // 不假装 LIMITED（那会在启动瞬间闪一下红灯）。
  if (!peers.diag) return reachableCount.value > 0 ? 'live' : 'limited'
  return peers.diag.discoveryState
})

const lightText = computed(
  () =>
    ({
      live: 'LIVE',
      partial: 'PARTIAL',
      limited: 'LIMITED'
    })[light.value]
)

const sameSubnet = computed(() => peers.diag?.sameSubnetPeers ?? reachableCount.value)
const seedCount = computed(() => peers.diag?.seedCount ?? 0)
const seedAvailable = computed(() => peers.diag?.seedAvailable ?? 0)

/** 悬停说明：把「为什么是这个颜色」讲清楚，否则红点只会让人以为软件坏了。 */
const lightTip = computed(() => {
  const lines = [`同网段邻居：${sameSubnet.value} 个（广播/组播发现且可达）`]
  lines.push(
    seedCount.value > 0
      ? `跨网段种子：可用 ${seedAvailable.value}/${seedCount.value}`
      : '未配置种子（单网段部署无需种子）'
  )
  if (light.value === 'partial') {
    lines.push('发现能力有缺口：同网段或跨网段其中一条通路不可用')
    lines.push('详情：设置 → 部署自检')
  }
  if (light.value === 'limited') {
    lines.push('没有任何可用的发现通路：检查网卡/防火墙，或配置跨网段种子')
  }
  return lines.join('\n')
})
</script>

<template>
  <aside class="rail">
    <!-- 左 1：64px 窄轨。所有入口都映射到现有状态或已有弹层 / 菜单，不新增未实现功能。 -->
    <nav class="nav-rail" aria-label="快捷导航">
      <div class="rail-logo" title="蜂群 SwarmLink · P2P Mesh Net">蜂</div>

      <button
        class="rail-item"
        :class="{ on: tab === 'contacts' && !ui.panel }"
        title="聊天 / 联系人"
        aria-label="聊天与联系人"
        @click="goChat"
      >
        <Icon name="chat" :size="19" />
        <span class="rail-label">聊天</span>
      </button>

      <button
        class="rail-item"
        :class="{ on: ui.panel === 'share' }"
        title="共享文件（一级页面）"
        aria-label="共享文件"
        @click="toggleSharePage"
      >
        <Icon name="share" :size="19" />
        <span class="rail-label">共享</span>
      </button>

      <button
        class="rail-item"
        :class="{ on: ui.panel === 'transfers' }"
        title="文件传输（一级页面）"
        aria-label="文件传输"
        @click="toggleTransferPage"
      >
        <Icon name="swapH" :size="19" />
        <span class="rail-label">传输</span>
        <span v-if="transfers.activeJobs.length" class="rail-dot" />
      </button>

      <button
        class="rail-item"
        :class="{ on: ui.panel === 'search' }"
        title="搜索聊天记录（Ctrl+K）"
        aria-label="搜索聊天记录"
        @click="ui.openSearch('')"
      >
        <Icon name="search" :size="19" />
        <span class="rail-label">搜索</span>
      </button>

      <div class="rail-spacer" />

      <button class="rail-item" :title="themeTitle" :aria-label="themeTitle" @click="ui.toggleTheme()">
        <Icon :name="themeIcon" :size="19" />
        <span class="rail-label">{{ themeLabel }}</span>
      </button>

      <button
        class="rail-item"
        :class="{ on: ui.panel === 'settings' || ui.panel === 'debug' }"
        title="设置（一级页面）"
        @click="toggleSettingsPage"
      >
        <Icon name="sliders" :size="19" />
        <span class="rail-label">设置</span>
      </button>

      <button
        class="self-avatar-btn"
        :class="{ on: menuOpen }"
        :title="self?.displayName ? `${self.displayName}（本机菜单）` : '打开功能菜单'"
        aria-label="本机菜单"
        @click.stop="toggleMenu"
      >
        <Avatar
          :seed="self?.nodeId ?? 'self'"
          :name="self?.displayName ?? ''"
          :size="36"
          :online="true"
        />
      </button>
    </nav>

    <!-- 左 2：会话列（宽 --list-w，随窗口断点自动收窄） -->
    <div class="session-col">
      <div class="session-head">
        <span class="session-title">消息</span>
        <button class="plus-btn" title="新建群聊" aria-label="新建群聊" @click="showCreate = true">
          <Icon name="plus" :size="17" />
        </button>
      </div>

      <header class="rail-head">
      <div class="find">
        <label class="search">
          <Icon name="search" :size="14" />
          <input
            ref="searchEl"
            v-model="query"
            type="text"
            :placeholder="searchPlaceholder"
            :title="hotkeys.withHint('搜索会话 / 节点', 'focus_search')"
            spellcheck="false"
            @keydown.enter="openHistorySearch"
          />
          <button
            v-if="query"
            class="icon-btn clear"
            title="清除"
            aria-label="清除搜索"
            @click="query = ''"
          >
            <Icon name="x" :size="13" />
          </button>
        </label>

        <!-- 聊天记录搜索的入口。放在筛选框右侧而不是塞进页面菜单里：
             用户「想找一句话」时手已经在输入框里了，就地回车/点一下最短。 -->
        <button
          class="icon-btn"
          title="搜索聊天记录（Ctrl+K）"
          aria-label="搜索聊天记录"
          @click="openHistorySearch"
        >
          <Icon name="clock" :size="16" />
        </button>
      </div>

      <!-- 视图切换：联系人与群组改成图标 + 标签两个页签，而不是在同一列表里纵向排布。
           两者是不同性质的条目（人 vs 会话容器），混排时用户得自己找分隔线；
           计数并入标签，切换前就能知道另一侧有没有内容。 -->
      <div class="tabs" role="tablist" aria-label="切换联系人与群组">
        <button
          class="tab"
          :class="{ on: tab === 'contacts' }"
          role="tab"
          :aria-selected="tab === 'contacts'"
          @click="tab = 'contacts'"
        >
          <span>联系人</span>
          <span v-if="contactsCount" class="tab-count">{{ contactsCount }}</span>
        </button>
        <button
          class="tab"
          :class="{ on: tab === 'groups' }"
          role="tab"
          :aria-selected="tab === 'groups'"
          @click="tab = 'groups'"
        >
          <span>群组</span>
          <span v-if="groups.groups.length" class="tab-count">{{ groups.groups.length }}</span>
        </button>
      </div>
    </header>

    <!-- 网络状态条：保留源码已有的 LIVE / 同网段 / 种子诊断，只收窄内边距放进会话列 -->
    <div class="netstat" :title="lightTip">
      <span class="netstat__left">
        <span
          class="dot dot--static"
          :class="light === 'live' ? 'online' : light === 'partial' ? 'warn' : 'offline'"
        />
        {{ lightText }}
      </span>
      <span class="netstat__right">
        <span>同网段 {{ sameSubnet }}</span>
        <template v-if="seedCount > 0">
          <span class="netstat__sep">·</span>
          <span :class="{ 'netstat__bad': seedAvailable === 0 }">
            种子 {{ seedAvailable }}/{{ seedCount }}
          </span>
        </template>
      </span>
    </div>

    <div v-if="mock" class="banner">
      未连接后端：当前是降级预览数据，发送文件只会演示进度。
    </div>

    <div class="rail-body scroll">
      <!-- 群组页签 -->
      <template v-if="tab === 'groups'">
        <!-- 即使为空也保留分区头，否则「新建群聊」这个唯一入口就消失了 -->
        <div class="section-head">
          <span>群聊 · {{ matchedGroups.length }}</span>
          <button
            v-if="!searching"
            class="icon-btn mini"
            title="新建群聊"
            aria-label="新建群聊"
            @click="showCreate = true"
          >
            <Icon name="plus" :size="15" />
          </button>
        </div>
        <div v-if="noGroupMatch" class="empty">
          <div class="empty-title">没有匹配的群聊</div>
          <div>换个关键词，或者清空搜索看全部。</div>
        </div>
        <div v-else-if="!matchedGroups.length" class="hint">还没有群聊，点右上角 + 建一个。</div>
        <div
          v-for="g in matchedGroups"
          :key="g.groupId"
          class="list-row"
          :class="{ active: isActive(g.groupId) }"
          @click="openGroup(g)"
        >
          <Avatar :seed="g.groupId" :name="g.name" :size="40" shape="square" :online="null" />
          <div class="list-row-main">
            <div class="list-row-title nowrap">{{ g.name }}</div>
            <div class="list-row-sub">{{ groupSub(g) }}</div>
          </div>
          <div class="row-meta">
            <span class="row-time">{{ when(g.groupId, g.createdAt) }}</span>
            <span v-if="chat.unreadOf(g.groupId)" class="badge">
              {{ chat.unreadOf(g.groupId) > 99 ? '99+' : chat.unreadOf(g.groupId) }}
            </span>
          </div>
        </div>
      </template>

      <!-- 联系人页签 -->
      <template v-else>

        <!-- 在线好友 -->
        <template v-if="onlinePeers.length">
          <div class="section-head">
            <span>{{ searching ? '好友' : '在线' }} · {{ onlinePeers.length }}</span>
          </div>
          <div
            v-for="p in onlinePeers"
            :key="p.nodeId"
            class="list-row"
            :class="{ active: isActive(peerConvId(p)) }"
            :title="peerTitle(p)"
            @click="openPeer(p)"
          >
            <!-- 在线点用 reachable：正在广播、还没握手的节点也算「在」，
                 差别由下面的「未连接」标签表达，而不是把点画成灰色 -->
            <Avatar :seed="p.nodeId" :name="p.displayName" :size="40" :online="reachable(p)" />
            <div class="list-row-main">
              <div class="list-row-title nowrap">
                <span class="nowrap">{{ p.displayName }}</span>
                <!-- 只给「在线但未连接」加标识：它意味着首条消息要多等一个 RTT -->
                <span v-if="!p.connected" class="tag tag-unconn">未连接</span>
              </div>
              <div class="list-row-sub">{{ peerSub(p) }}</div>
            </div>
            <!-- 放在 .row-meta 之外当同级元素：.row-meta 是列式布局，
                 塞进去会让「带未读角标的行」比其它行更高 -->
            <button
              class="icon-btn mini"
              title="从本机列表移除"
              aria-label="从本机列表移除"
              @click.stop="askRemove(p)"
            >
              <Icon name="trash" :size="13" />
            </button>
            <div class="row-meta">
              <span class="row-time">{{ when(peerConvId(p), p.lastSeen) }}</span>
              <span v-if="chat.unreadOf(peerConvId(p))" class="badge">
                {{ chat.unreadOf(peerConvId(p)) > 99 ? '99+' : chat.unreadOf(peerConvId(p)) }}
              </span>
            </div>
          </div>
        </template>

        <!-- 离线好友 -->
        <template v-if="offlinePeers.length">
          <div class="section-head"><span>离线 · {{ offlinePeers.length }}</span></div>
          <div
            v-for="p in offlinePeers"
            :key="p.nodeId"
            class="list-row offline"
            :class="{ active: isActive(peerConvId(p)) }"
            @click="openPeer(p)"
          >
            <Avatar :seed="p.nodeId" :name="p.displayName" :size="40" :online="false" />
            <div class="list-row-main">
              <div class="list-row-title nowrap">{{ p.displayName }}</div>
              <div class="list-row-sub">{{ peerSub(p) }}</div>
            </div>
            <button
              class="icon-btn mini"
              title="从本机列表移除"
              aria-label="从本机列表移除"
              @click.stop="askRemove(p)"
            >
              <Icon name="trash" :size="13" />
            </button>
            <div class="row-meta">
              <span class="row-time">{{ when(peerConvId(p), p.lastSeen) }}</span>
            </div>
          </div>
        </template>

        <div v-if="noPeerMatch" class="empty">
          <div class="empty-title">没有匹配的联系人</div>
          <div>试试 NodeID 的前几位，或者直接搜地址。</div>
        </div>

        <!-- 用 ready 而不是 !loading：后台轮询每 3 秒跑一次，
             用 loading 会让这个空状态被反复卸载再挂载，肉眼就是定时闪一下。
             ready 一旦为真就不再回落，空状态也就不会再动。 -->
        <div v-else-if="noPeers" class="empty">
          <div class="empty-title">还没有发现任何节点</div>
          <div>同网段会自动广播发现；跨网段需要在设置里配置种子清单。</div>
          <button class="btn btn-soft" @click="ui.openPanel('settings')">
            <Icon name="sliders" :size="14" />打开设置
          </button>
        </div>
      </template>
    </div>

      <!-- 本人卡片（B1 SelfCard）：整卡与右侧菜单钮都打开原有功能菜单 -->
      <footer class="self-bar" @click="toggleMenu">
        <Avatar
          :seed="self?.nodeId ?? 'self'"
          :name="self?.displayName ?? ''"
          :size="34"
          :online="true"
        />
        <div class="self-main">
          <div class="self-name nowrap">{{ self?.displayName || '正在读取本机身份…' }}</div>
          <div class="self-sub faint nowrap">
            {{ self?.subnet || '—' }}
            <template v-if="self?.tcpPort"> · TCP {{ self.tcpPort }}</template>
          </div>
        </div>
        <button
          class="icon-btn"
          :class="{ on: menuOpen }"
          title="搜索 / 设置 / 共享 / 调试 / 传输"
          aria-label="打开功能菜单"
          @click.stop="toggleMenu"
        >
          <Icon name="chevronRight" :size="17" />
        </button>
      </footer>

      <div v-if="menuOpen" class="self-menu">
        <button class="menu-item" @click="pick('search')">
          <Icon name="clock" :size="15" />搜索聊天记录
        </button>
        <button class="menu-item" @click="pick('settings')">
          <Icon name="sliders" :size="15" />设置
        </button>
        <button class="menu-item" @click="pick('share')">
          <Icon name="share" :size="15" />共享中心
        </button>
        <button class="menu-item" @click="pick('debug')">
          <Icon name="activity" :size="15" />调试面板
        </button>
        <button class="menu-item" @click="pick('transfers')">
          <Icon name="folder" :size="15" />文件传输
        </button>
      </div>
    </div>

    <!-- 建群 -->
    <Modal v-if="showCreate" title="新建群聊" subtitle="v1.0 上限 20 人" :width="420" :height="480" @close="showCreate = false">
      <div class="form">
        <label class="field">
          <span>群名称</span>
          <input v-model="groupName" placeholder="例如：三号线联调" @keydown.enter="submitCreate" />
        </label>

        <div class="field">
          <span>初始成员（可多选，不含自己）</span>
          <div v-if="!peers.peers.length" class="faint small">暂无可选节点。</div>
          <div v-else class="picks">
            <label v-for="p in peers.peers" :key="p.nodeId" class="pick">
              <input v-model="memberIds" type="checkbox" :value="p.nodeId" />
              <Avatar :seed="p.nodeId" :name="p.displayName" :size="26" :online="null" />
              <span class="nowrap">{{ p.displayName }}</span>
              <span v-if="!p.online && !p.connected" class="tag">离线</span>
            </label>
          </div>
        </div>

        <div v-if="createError" class="err">{{ createError }}</div>
      </div>

      <template #head>
        <button class="btn btn-primary" :disabled="creating" @click="submitCreate">
          {{ creating ? '创建中…' : '创建' }}
        </button>
      </template>
    </Modal>

    <!-- 移除节点：文案必须把三条边界说清楚（只在本机、不是拉黑、会随对方上线恢复），
         否则用户会以为「删了就彻底断了」—— 后端的实际语义见设计文档 §5 -->
    <Modal
      v-if="removing"
      title="从列表移除节点"
      subtitle="只在本机生效，不会通知对方"
      :width="440"
      :height="300"
      @close="removing = null"
    >
      <div class="form">
        <div class="confirm-lead">将把「{{ removing.displayName }}」从本机列表中移除。</div>
        <div class="faint small">
          对方不会收到任何通知，别人的列表也不变，历史消息也不会被删除。
          这也不是拉黑：不会拒绝对方的握手与连接，只是让它不再出现在你的列表里。
          该节点若再次上线（或与它重新握手），会自动回到列表 ——
          因此它适合清理已经失效的旧身份，不适合屏蔽一个还在使用的节点。
        </div>
        <div v-if="removeError" class="err">{{ removeError }}</div>
      </div>

      <template #head>
        <button class="btn btn-primary" :disabled="removeBusy" @click="confirmRemove">
          {{ removeBusy ? '移除中…' : '移除' }}
        </button>
      </template>
    </Modal>
  </aside>
</template>

<style scoped>
/* 外层仍是 App 三栏栅格的第 1 列，内部切成「64 窄轨 + 自适应会话列」。
   方案 B：窄轨与会话列同为纯白面板（一体白），中间无硬分隔线，仅会话列对外有 1px 浅绿边。 */
.rail {
  position: relative;
  display: grid;
  grid-template-columns: var(--nav-w) minmax(0, 1fr);
  min-height: 0;
  min-width: 0;
  height: 100%;
  background: var(--bg-panel);
}

/* ---------------------------------------------------------------- 64 窄轨 */

.nav-rail {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 10px;
  padding: 16px 8px 16px;
  min-height: 0;
  background: var(--bg-panel);
}

.rail-logo {
  width: 40px;
  height: 40px;
  margin-bottom: 6px;
  border-radius: 12px;
  background: var(--accent);
  color: var(--accent-ink);
  font-family: var(--font-display);
  font-size: 18px;
  font-weight: 700;
  display: grid;
  place-items: center;
  user-select: none;
  flex: 0 0 auto;
}

/* B8/B9 Nav 项：48×50，图标在上（19px）、文字在下（10px），选中态浅绿圆角块 */
.rail-item {
  position: relative;
  width: 48px;
  height: 50px;
  flex: 0 0 auto;
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 3px;
  border-radius: 14px;
  color: var(--text-secondary);
  transition: background var(--dur-1) var(--ease), color var(--dur-1) var(--ease);
}

.rail-item:hover {
  background: var(--bg-sunken);
  color: var(--accent-strong);
}

.rail-item.on {
  background: var(--accent-soft);
  color: var(--accent-strong);
}

.rail-label {
  font-size: 10px;
  line-height: 13px;
  font-weight: 500;
}

.rail-item.on .rail-label {
  font-weight: 600;
}

.rail-dot {
  position: absolute;
  top: 4px;
  right: 9px;
  width: 7px;
  height: 7px;
  border: 1.5px solid var(--bg-panel);
  border-radius: 50%;
  background: var(--accent);
}

.rail-spacer {
  flex: 1 1 auto;
}

.self-avatar-btn {
  padding: 0;
  margin-top: 6px;
  flex: 0 0 auto;
  border-radius: 50%;
  outline: 2px solid transparent;
  outline-offset: 2px;
}

.self-avatar-btn:hover,
.self-avatar-btn.on {
  outline-color: var(--accent);
}

/* ---------------------------------------------------------------- 会话列 */

.session-col {
  display: flex;
  flex-direction: column;
  min-width: 0;
  min-height: 0;
  height: 100%;
  background: var(--bg-panel);
  border-right: 1px solid var(--divider);
}

.session-head {
  flex: 0 0 auto;
  height: var(--head-h);
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 4px 18px 0 20px;
}

.session-title {
  font-family: var(--font-display);
  font-size: 19px;
  font-weight: 700;
  letter-spacing: -0.01em;
  color: var(--text-primary);
}

.plus-btn {
  width: 30px;
  height: 30px;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  border: 1px solid var(--divider-strong);
  border-radius: 9px;
  background: var(--bg-panel);
  color: var(--text-primary);
  transition: border-color var(--dur-1) var(--ease), color var(--dur-1) var(--ease);
}

.plus-btn:hover {
  border-color: var(--accent);
  color: var(--accent-strong);
  background: var(--accent-soft);
}

.rail-head {
  flex: 0 0 auto;
  padding: 8px 14px 4px;
}

.netstat {
  flex: 0 0 auto;
  margin: 2px 16px 0;
  padding: 4px 0;
  background: transparent;
  font-size: 11px;
  color: var(--text-muted);
}

.netstat .netstat__left {
  font-weight: 500;
}

.netstat__right {
  color: var(--text-muted);
}

.rail .banner {
  margin: 6px 14px 2px;
  padding: 7px 10px;
  border: 1px solid color-mix(in oklch, var(--warn) 18%, transparent);
  border-radius: var(--r-sm);
  font-size: 11px;
  line-height: 1.5;
}

/* 筛选框 + 聊天记录搜索入口 */
.find {
  display: flex;
  align-items: center;
  gap: 6px;
}

.search {
  flex: 1 1 auto;
  min-width: 0;
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 0 12px;
  border-radius: 10px;
  background: var(--bg-sunken);
  border: 1px solid transparent;
  color: var(--text-muted);
  transition: border-color var(--dur-2) var(--ease), box-shadow var(--dur-2) var(--ease);
}

.search:focus-within {
  background: var(--bg-panel);
  border-color: var(--accent);
  box-shadow: 0 0 0 3px var(--accent-soft);
  color: var(--text-secondary);
}

.search input {
  flex: 1 1 auto;
  height: 36px;
  padding: 0;
  border: 0;
  background: none;
  font-size: var(--fs-md);
  color: var(--text-primary);
}

.search input:hover,
.search input:focus {
  background: none;
  border-color: transparent;
  box-shadow: none;
}

.clear {
  width: 20px;
  height: 20px;
  border: 0;
  color: var(--text-muted);
}

/* 分段页签：浅灰绿凹槽 + 白色浮起选中片 */
.tabs {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 4px;
  margin-top: 10px;
  padding: 4px;
  border-radius: 11px;
  background: var(--bg-sunken);
  border: 0;
}

.tab {
  display: flex;
  align-items: center;
  justify-content: center;
  gap: 6px;
  height: 32px;
  padding: 0 8px;
  border-radius: 8px;
  font-size: var(--fs-md);
  font-weight: 500;
  color: var(--text-secondary);
}

.tab:hover:not(.on) {
  color: var(--text-primary);
}

.tab.on {
  background: var(--bg-panel);
  color: var(--text-primary);
  font-weight: 600;
  box-shadow: 0 1px 4px rgb(24 38 30 / 0.08);
}

.tab-count {
  min-width: 19px;
  height: 18px;
  padding: 0 6px;
  border-radius: 999px;
  background: transparent;
  color: var(--text-muted);
  font-family: var(--font-mono);
  font-size: 10.5px;
  font-weight: 600;
  line-height: 18px;
  text-align: center;
}

.tab.on .tab-count {
  background: var(--accent-soft);
  color: var(--accent-strong);
}

/* ---------------------------------------------------------------- 列表 */

.rail-body {
  flex: 1 1 auto;
  min-height: 0;
  padding: 0 12px 10px;
}

.rail-body .section-head {
  padding: 12px 8px 6px;
  font-size: var(--fs-xs);
  font-weight: 500;
  color: var(--text-secondary);
}

.icon-btn.mini {
  width: 24px;
  height: 24px;
  border-radius: var(--r-xs);
}

.list-row {
  display: flex;
  align-items: center;
  gap: 11px;
  margin-bottom: 4px;
  padding: 10px 11px;
  border: 1px solid transparent;
  border-radius: 14px;
  cursor: pointer;
  transition: background var(--dur-1) var(--ease), border-color var(--dur-1) var(--ease),
    box-shadow var(--dur-1) var(--ease);
}

.list-row:hover {
  background: var(--bg-sunken);
  transform: none;
}

/* B1 选中行：白底 + 浅绿描边 + 轻投影，无左侧竖条 */
.list-row.active {
  background: var(--bg-panel);
  border-color: color-mix(in oklch, var(--accent) 42%, transparent);
  box-shadow: 0 3px 10px -6px rgb(22 163 74 / 0.25);
}

.list-row.offline {
  opacity: 0.72;
}

.list-row.offline :deep(.avatar) {
  opacity: 0.75;
}

.list-row-main {
  flex: 1 1 auto;
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 3px;
}

.list-row-title {
  display: flex;
  align-items: center;
  gap: 6px;
  font-family: var(--font-body);
  font-size: 14px;
  font-weight: 600;
  color: var(--text-primary);
}

.tag-unconn {
  background: var(--warn-soft);
  color: var(--warn);
  font-family: var(--font-body);
  font-size: 10px;
  padding: 0 6px;
}

.list-row-sub {
  font-size: 12px;
  color: var(--text-secondary);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

/* 移除按钮平时收起，hover 该行才出现，避免一列垃圾桶破坏纸面安静感 */
.list-row .icon-btn.mini {
  opacity: 0;
  flex: 0 0 auto;
  transition: opacity var(--dur-1) var(--ease);
}

.list-row:hover .icon-btn.mini {
  opacity: 1;
}

.row-meta {
  flex: 0 0 auto;
  display: flex;
  flex-direction: column;
  align-items: flex-end;
  justify-content: center;
  gap: 5px;
  align-self: stretch;
}

.row-time {
  font-family: var(--font-mono);
  font-size: 11px;
  color: var(--text-muted);
  font-variant-numeric: tabular-nums;
}

.hint {
  padding: 6px 10px;
  font-size: var(--fs-sm);
  color: var(--text-muted);
}

/* ---------------------------------------------------------------- 本人卡片（B1 SelfCard） */

.self-bar {
  flex: 0 0 auto;
  display: flex;
  align-items: center;
  gap: 10px;
  margin: 8px 14px 14px;
  padding: 10px 11px;
  border-radius: 14px;
  background: var(--bg-panel);
  border: 1px solid var(--divider-strong);
  box-shadow: 0 2px 8px -6px rgb(24 38 30 / 0.15);
  cursor: pointer;
  transition: border-color var(--dur-1) var(--ease);
}

.self-bar:hover {
  border-color: #86efac;
  background: var(--bg-panel);
}

.self-main {
  flex: 1 1 auto;
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.self-name {
  font-size: 13.5px;
  font-weight: 600;
  color: var(--text-primary);
}

.self-sub {
  font-size: 11px;
  overflow: hidden;
  text-overflow: ellipsis;
}

.self-bar > .icon-btn {
  width: 26px;
  height: 26px;
  color: var(--text-muted);
}

.self-menu {
  position: absolute;
  left: 16px;
  bottom: 76px;
  z-index: 40;
  min-width: 176px;
  padding: 6px;
  border-radius: var(--r-md);
  background: var(--bg-elevated);
  border: 1px solid var(--divider-strong);
  box-shadow: var(--shadow-lg);
  transform-origin: bottom left;
  animation: sl-pop var(--dur-2) var(--ease) both;
}

.menu-item {
  display: flex;
  align-items: center;
  gap: 9px;
  width: 100%;
  height: 32px;
  padding: 0 10px;
  border-radius: var(--r-xs);
  font-size: var(--fs-md);
  color: var(--text-primary);
}

.menu-item:hover {
  background: var(--bg-hover);
  color: var(--accent-strong);
}

/* ---------------------------------------------------------------- 建群 / 移除 */

/* Modal .body 已带 14px 16px，内层只补少量内缩，避免正文左右被挤到 36px */
.form {
  display: flex;
  flex-direction: column;
  gap: 16px;
  padding: 4px 4px 8px;
}

.form .small {
  line-height: 1.8;
  color: var(--text-secondary);
}

.confirm-lead {
  font-size: var(--fs-md);
  font-weight: 600;
  line-height: 1.5;
  color: var(--text-primary);
}

.field {
  display: flex;
  flex-direction: column;
  gap: 7px;
  font-size: var(--fs-sm);
  color: var(--text-secondary);
}

.picks {
  display: flex;
  flex-direction: column;
  gap: 2px;
  max-height: 240px;
  overflow-y: auto;
}

.pick {
  display: flex;
  align-items: center;
  gap: 9px;
  padding: 6px 8px;
  border-radius: var(--r-sm);
  font-size: var(--fs-md);
  color: var(--text-primary);
  cursor: pointer;
  transition: background var(--dur-1) var(--ease);
}

.pick:hover {
  background: var(--bg-hover);
}

.pick input {
  width: 15px;
  height: 15px;
  flex: 0 0 auto;
}

.err {
  padding: 8px 10px;
  border-radius: var(--r-sm);
  background: var(--danger-soft);
  color: var(--danger);
  font-size: var(--fs-sm);
}

.small {
  font-size: var(--fs-sm);
}
</style>
