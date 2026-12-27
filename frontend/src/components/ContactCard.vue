<script setup lang="ts">
/**
 * 右栏「资料」：当前会话对象的身份与网络事实。
 *
 * 方案 B「晴空纸面」版式：
 *   - 单聊：居中大头像 + 状态胶囊 + 双主按钮（发送文件 / 共享中心）+ 分组白卡
 *     （连接状态 / 安全 / 可折叠技术信息 / 会话管理）。
 *   - 群聊：左对齐群头像与在线摘要 + 群管理入口 + 成员白卡（对应 B6）。
 * 所有数据与操作均来自现有 store / API，不新增未实现功能。
 */
import { computed, ref } from 'vue'

import Avatar from './Avatar.vue'
import GroupInfoPanel from './GroupInfoPanel.vue'
import Icon from './Icon.vue'
import Modal from './Modal.vue'
import type { Group, Peer } from '../api/types'
import { useChatStore } from '../stores/chat'
import { useGroupStore } from '../stores/group'
import { usePeersStore } from '../stores/peers'
import { useUiStore } from '../stores/ui'
import { canClear, canRestore } from '../utils/clearView'
import { ago, fullTime } from '../utils/format'

const props = defineProps<{
  convId: string
  peer?: Peer
  group?: Group
}>()

const emit = defineEmits<{ (e: 'send-file'): void }>()

const groups = useGroupStore()
const chat = useChatStore()
const peers = usePeersStore()
const ui = useUiStore()

function memberSubText(m: { nodeId: string; role: string; active?: boolean; state?: string }): string {
  if (!m.active) return groups.memberStateLabel(m as any) || '不在群'
  const p = peers.byId(m.nodeId)
  const online = p && (p.online || p.connected)
  const role = m.role === 'owner' ? '群主' : '成员'
  return `${role} · ${online ? '在线' : '离线'}`
}

const copied = ref('')
const groupManageOpen = ref(false)
const techOpen = ref(false)

/** 状态标签：把「在线」与「连接可用」分开说，避免用户误以为随时可发。 */
const presence = computed(() => {
  const p = props.peer
  if (!p) return { text: '群聊', cls: 'brand' }
  if (p.connected) return { text: '可即时送达', cls: 'ok' }
  if (p.online) return { text: '在线（未连接）', cls: 'brand' }
  if (p.state === 'offline') return { text: '离线', cls: 'err' }
  return { text: '已发现', cls: '' }
})

const linkText = computed(() => {
  const p = props.peer
  if (!p) return '—'
  if (p.connected) return '直连 · 已握手'
  if (p.online) return '可达 · 发送时按需拨号'
  return '离线 · 不接收实时消息'
})

const delayText = computed(() => {
  const p = props.peer
  if (!p || !p.connected || p.rttMs <= 0) return '—'
  return `${p.rttMs} ms`
})

const quality = computed(() => {
  const p = props.peer
  if (!p || !p.connected) return { level: 0, text: '无连接' }
  const ms = p.rttMs
  if (ms <= 0) return { level: 0, text: '测量中' }
  if (ms <= 30) return { level: 5, text: `优 · ${ms}ms` }
  if (ms <= 80) return { level: 4, text: `良 · ${ms}ms` }
  if (ms <= 200) return { level: 3, text: `一般 · ${ms}ms` }
  return { level: 2, text: `较差 · ${ms}ms` }
})

async function copy(text: string, what: string): Promise<void> {
  try {
    await navigator.clipboard.writeText(text)
    copied.value = what
    window.setTimeout(() => (copied.value = ''), 1500)
  } catch {
    // WebView 未授予剪贴板权限时静默失败：用户仍可手动选中文本
  }
}

// ---------------------------------------------------------------- 会话管理（与顶栏同一套 store 动作）
async function clearView(): Promise<void> {
  try {
    const conv = chat.activeConversation
    if (!conv) return
    await chat.clearConversation(conv)
    ui.notify('已清空当前聊天区（消息未删除，可查看历史恢复）')
  } catch (e: any) {
    ui.notify(String(e?.message ?? e) || '清空失败')
  }
}

async function restoreView(): Promise<void> {
  try {
    const conv = chat.activeConversation
    if (!conv) return
    await chat.restoreConversation(conv)
    ui.notify('已恢复显示被清空的消息')
  } catch (e: any) {
    ui.notify(String(e?.message ?? e) || '恢复显示失败')
  }
}

// ---------------------------------------------------------------- 移除节点（与左栏同一确认口径）
const showRemove = ref(false)
const removeBusy = ref(false)
const removeError = ref('')

async function confirmRemove(): Promise<void> {
  const p = props.peer
  if (!p) return
  removeBusy.value = true
  removeError.value = ''
  try {
    await peers.remove(p.nodeId)
    showRemove.value = false
  } catch (e: any) {
    removeError.value = String(e?.message ?? e)
    return
  } finally {
    removeBusy.value = false
  }
  try {
    await chat.loadConversations()
  } catch {
    // 忽略：会话状态可重算
  }
}
</script>

<template>
  <div class="card">
    <!-- 单聊资料头（B1） -->
    <div v-if="peer" class="profile">
      <Avatar :seed="peer.nodeId || convId" :name="peer.displayName" :size="66" shape="circle"
        :online="peer.connected || peer.online" />
      <div class="profile__name">{{ peer.displayName }}</div>
      <span class="profile__status" :class="presence.cls">
        <span class="dot dot--static" />
        {{ presence.text }}
      </span>

      <div class="profile-actions">
        <button class="card-btn card-btn--primary" @click="emit('send-file')">
          <Icon name="send" :size="15" />发送文件
        </button>
        <button class="card-btn card-btn--soft" @click="ui.openPanel('share')">
          <Icon name="folder" :size="15" />共享中心
        </button>
      </div>
    </div>

    <!-- 群资料头（B6） -->
    <template v-if="group">
      <div class="group-profile">
        <Avatar :seed="group.groupId" :name="group.name" :size="46" shape="square" :online="null" />
        <div class="gp-main">
          <div class="profile__name gp-name">{{ group.name }}</div>
          <div class="gp-sub">{{ groups.onlineCount(group) }} / {{ groups.memberCount(group) }} 人在线 · epoch {{ group.epoch }}</div>
        </div>
      </div>
      <div class="profile-actions">
        <button class="card-btn card-btn--soft" @click="groupManageOpen = true">
          <Icon name="edit" :size="14" />群信息与管理
        </button>
        <button class="card-btn card-btn--soft" @click="ui.openPanel('share')">
          <Icon name="folder" :size="14" />共享中心
        </button>
      </div>
    </template>

    <!-- 连接状态白卡 -->
    <div v-if="peer" class="info-card">
      <div class="info-card__head">
        <span class="info-card__title">连接状态</span>
        <span class="info-card__side" :class="{ 'is-ok': quality.level >= 4 }">{{ quality.text }}</span>
      </div>
      <div class="kv-row">
        <span class="k">延迟</span>
        <span class="v mono">{{ delayText }}</span>
      </div>
      <div class="kv-row">
        <span class="k">链路</span>
        <span class="v">{{ linkText }}</span>
      </div>
      <div class="signal-line">
        <div class="signal" :class="{ idle: quality.level === 0 }">
          <span v-for="n in 5" :key="n" :class="{ dim: n > quality.level }" />
        </div>
        <span class="signal-caption">{{ quality.level === 0 ? '当前无活跃直连会话' : '链路信号强度' }}</span>
      </div>
    </div>

    <!-- 安全白卡 -->
    <div v-if="peer" class="info-card">
      <div class="info-card__head">
        <span class="info-card__title">安全</span>
      </div>
      <div class="kv-row">
        <span class="k with-ico"><Icon name="shield" :size="14" />身份认证</span>
        <span class="v on">{{ peer.connected ? 'Ed25519 已通过' : '握手时校验' }}</span>
      </div>
      <div class="kv-row">
        <span class="k">传输加密</span>
        <span class="v warn-v" title="协议已预留 Flags.ENCRYPTED 与 KEY_EXCHANGE，v1.1 启用">v1.1 计划启用</span>
      </div>
    </div>

    <!-- 技术信息：默认折叠，点击展开（B1） -->
    <details v-if="peer" class="info-card tech-card" :open="techOpen" @toggle="techOpen = ($event.target as HTMLDetailsElement).open">
      <summary>
        <span>技术信息</span>
        <Icon name="chevron" :size="14" class="sum-chev" :class="{ open: techOpen }" />
      </summary>
      <div class="tech-body">
        <div class="kv-row">
          <span class="k">节点 ID</span>
          <span class="v v-id mono">
            <span class="id-text" :title="peer.nodeId">{{ peer.nodeId }}</span>
            <button class="kv-copy" title="复制节点 ID" aria-label="复制节点 ID" @click="copy(peer.nodeId, 'id')">
              <Icon :name="copied === 'id' ? 'check' : 'copy'" :size="13" />
            </button>
          </span>
        </div>
        <div class="kv-row">
          <span class="k">地址</span>
          <span class="v mono">{{ peer.lastAddr || '未知' }}</span>
        </div>
        <div class="kv-row">
          <span class="k">子网</span>
          <span class="v">{{ peer.subnet || '未知' }}</span>
        </div>
        <div class="kv-row">
          <span class="k">发现方式</span>
          <span class="v">{{ peer.source || '—' }}</span>
        </div>
        <div class="kv-row">
          <span class="k">最后出现</span>
          <span class="v" :title="fullTime(peer.lastSeen)">{{ ago(peer.lastSeen) }}</span>
        </div>
      </div>
    </details>

    <!-- 会话管理白卡（B1） -->
    <div v-if="peer" class="info-card">
      <div class="info-card__head">
        <span class="info-card__title">会话管理</span>
      </div>
      <div class="kv-row">
        <span class="k">清空聊天区</span>
        <div class="v-btns">
          <button class="link-btn" :disabled="!canClear(chat.activeMessages.length)" @click="clearView">清空</button>
          <button class="link-btn" :disabled="!canRestore(chat.clearedAtOf(convId))" @click="restoreView">查看历史</button>
        </div>
      </div>
      <div class="kv-row">
        <span class="k">移除节点（仅本机）</span>
        <button class="link-btn link-btn--danger" @click="showRemove = true; removeError = ''">移除</button>
      </div>
      <p class="card-foot-note">清空不删除消息；移除节点不会删除历史，也不是拉黑。</p>
    </div>

    <!-- 群聊成员白卡（B6） -->
    <template v-if="group">
      <div class="info-card">
        <div class="info-card__head">
          <span class="info-card__title">成员 · {{ groups.memberCount(group) }}</span>
          <button v-if="group.state !== 'dissolved'" class="mini-add" title="邀请 / 管理成员" aria-label="邀请成员"
            @click="groupManageOpen = true">
            <Icon name="plus" :size="14" />
          </button>
        </div>
        <div class="member-list">
          <div v-for="m in group.members" :key="m.nodeId" class="member-row" :class="{ inactive: !m.active }">
            <Avatar :seed="m.nodeId" :name="m.displayName" :size="30" :online="null" />
            <div class="m-main">
              <div class="m-name nowrap">{{ m.displayName }}</div>
              <div class="m-sub">{{ memberSubText(m) }}</div>
            </div>
          </div>
        </div>
      </div>
      <div v-if="group.state !== 'dissolved'" class="group-danger-row">
        <button class="btn btn-soft btn-block" @click="groupManageOpen = true">群设置 / 成员管理</button>
      </div>
    </template>

    <GroupInfoPanel v-if="groupManageOpen && group" :group="group" @close="groupManageOpen = false" />

    <!-- 移除节点确认：文案与左栏同一口径 -->
    <Modal v-if="showRemove && peer" title="从列表移除节点" subtitle="只在本机生效，不会通知对方"
      :width="440" :height="300" @close="showRemove = false">
      <div class="rm-form">
        <div class="rm-lead">将把「{{ peer.displayName }}」从本机列表中移除。</div>
        <div class="rm-body">
          只在本机移除，不会通知对方，也不会删除已有聊天记录。<br />
          这不是拉黑：对方再次上线广播或与你握手时，仍会自动出现在列表里。
        </div>
        <div v-if="removeError" class="rm-err">{{ removeError }}</div>
      </div>
      <template #head>
        <button class="btn btn-primary" :disabled="removeBusy" @click="confirmRemove">
          {{ removeBusy ? '移除中…' : '移除' }}
        </button>
      </template>
    </Modal>
  </div>
</template>

<style scoped>
.card {
  display: flex;
  flex-direction: column;
  gap: 12px;
  padding: 14px 16px 20px;
}

/* ---------------------------------------------------------------- 资料头 */

.profile {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 8px;
  padding: 4px 0 2px;
}

.profile__name {
  font-family: var(--font-body);
  font-size: 18px;
  font-weight: 700;
  color: var(--text-primary);
  text-align: center;
  word-break: break-word;
  margin-top: 4px;
}

.profile__status {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 4px 12px;
  border-radius: 999px;
  background: var(--accent-soft);
  color: var(--accent-strong);
  font-size: var(--fs-xs);
  font-weight: 500;
}

.profile__status .dot {
  background: currentColor;
  width: 6px;
  height: 6px;
}

.profile__status.brand {
  background: var(--bg-panel);
  border: 1px solid var(--divider);
  color: var(--text-secondary);
}

.profile__status.err {
  background: var(--danger-soft);
  color: var(--danger);
}

.profile-actions {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 10px;
  width: 100%;
  margin-top: 10px;
}

.card-btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  gap: 7px;
  height: 38px;
  padding: 0 10px;
  border-radius: 11px;
  font-size: 13px;
  font-weight: 600;
  border: 1px solid transparent;
  white-space: nowrap;
  transition: background var(--dur-1) var(--ease), transform var(--dur-1) var(--ease);
}

.card-btn:active {
  transform: scale(0.98);
}

.card-btn--primary {
  background: var(--accent);
  color: #ffffff;
}

.card-btn--primary:hover {
  background: var(--accent-strong);
}

.card-btn--soft {
  background: var(--bg-hover);
  color: var(--accent-strong);
  border-color: var(--divider);
}

.card-btn--soft:hover {
  background: var(--accent-soft);
}

/* 群资料头 */
.group-profile {
  display: flex;
  align-items: center;
  gap: 12px;
  padding: 2px 0 0;
}

.gp-main {
  flex: 1 1 auto;
  min-width: 0;
}

.gp-name {
  text-align: left;
  margin-top: 0;
  font-size: 16px;
  overflow: hidden;
  white-space: nowrap;
  text-overflow: ellipsis;
}

.gp-sub {
  margin-top: 4px;
  font-size: 12px;
  color: var(--text-secondary);
}

/* ---------------------------------------------------------------- 分组白卡 */

.info-card {
  padding: 13px 14px;
  border: 1px solid var(--divider);
  border-radius: 14px;
  background: var(--bg-panel);
}

.info-card__head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  margin-bottom: 8px;
}

.info-card__title {
  font-size: 13px;
  font-weight: 600;
  color: var(--text-primary);
}

.info-card__side {
  font-size: 11.5px;
  color: var(--text-muted);
}

.info-card__side.is-ok {
  color: var(--accent-strong);
  font-weight: 500;
}

.kv-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding: 7px 0;
}

.k {
  flex: 0 0 auto;
  display: inline-flex;
  align-items: center;
  gap: 6px;
  font-size: 12.5px;
  color: var(--text-secondary);
}

.k.with-ico {
  color: var(--text-primary);
}

.v {
  min-width: 0;
  font-size: 12px;
  font-weight: 500;
  color: var(--text-primary);
  text-align: right;
}

.v.on {
  color: var(--accent-strong);
  font-weight: 600;
}

.v.warn-v {
  color: var(--warn);
  font-weight: 400;
}

.signal-line {
  display: flex;
  align-items: center;
  gap: 10px;
  margin-top: 4px;
  padding-top: 8px;
  border-top: 1px solid var(--divider);
}

.signal {
  display: flex;
  align-items: flex-end;
  gap: 3px;
  height: 16px;
}

.signal span {
  width: 5px;
  border-radius: 2px;
  background: var(--accent);
}

.signal span:nth-child(1) { height: 35%; }
.signal span:nth-child(2) { height: 50%; }
.signal span:nth-child(3) { height: 68%; }
.signal span:nth-child(4) { height: 85%; }
.signal span:nth-child(5) { height: 100%; }
.signal span.dim { opacity: 0.2; animation: none; transform: none; }
.signal.idle span { background: var(--text-muted); animation: none; transform: none; opacity: 0.35; }

.signal-caption {
  font-size: 11px;
  color: var(--text-muted);
}

/* 技术信息折叠 */
.tech-card {
  padding: 0;
}

.tech-card summary {
  list-style: none;
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 12px 14px;
  font-size: 13px;
  font-weight: 600;
  color: var(--text-primary);
  cursor: pointer;
  user-select: none;
}

.tech-card summary::-webkit-details-marker {
  display: none;
}

.sum-chev {
  color: var(--text-muted);
  transition: transform var(--dur-1) var(--ease);
}

.sum-chev.open {
  transform: rotate(180deg);
}

.tech-body {
  padding: 0 14px 10px;
  border-top: 1px solid var(--divider);
}

.tech-body .kv-row {
  padding: 6px 0;
}

.v-id {
  flex: 1 1 auto;
  display: inline-flex;
  justify-content: flex-end;
  align-items: center;
  gap: 6px;
  font-size: 11px;
}

.id-text {
  max-width: 128px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.kv-copy {
  color: var(--text-muted);
  padding: 2px;
}

.kv-copy:hover {
  color: var(--accent-strong);
}

/* 会话管理按钮 */
.v-btns {
  display: inline-flex;
  align-items: center;
  gap: 8px;
}

.link-btn {
  padding: 3px 9px;
  border-radius: 7px;
  font-size: 12px;
  font-weight: 500;
  color: var(--accent-strong);
  background: transparent;
}

.link-btn:hover:not(:disabled) {
  background: var(--accent-soft);
}

.link-btn:disabled {
  opacity: 0.38;
}

.link-btn--danger {
  color: var(--danger);
}

.link-btn--danger:hover {
  background: var(--danger-soft);
}

.card-foot-note {
  margin: 6px 0 0;
  font-size: 11px;
  line-height: 1.55;
  color: var(--text-muted);
}

/* 群成员列表 */
.mini-add {
  width: 24px;
  height: 24px;
  display: grid;
  place-items: center;
  border-radius: 7px;
  color: var(--accent-strong);
}

.mini-add:hover {
  background: var(--accent-soft);
}

.member-list {
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.member-row {
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 7px 4px;
  border-radius: 8px;
}

.member-row:hover {
  background: var(--bg-sunken);
}

.member-row.inactive {
  opacity: 0.55;
}

.m-main {
  flex: 1 1 auto;
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.m-name {
  display: flex;
  align-items: center;
  gap: 6px;
  font-size: 13px;
  font-weight: 600;
  color: var(--text-primary);
}

.m-role {
  font-size: 11px;
  font-weight: 400;
  color: var(--accent-strong);
}

.m-sub {
  font-size: 11px;
  color: var(--text-muted);
}

.group-danger-row .btn {
  height: 34px;
  border-radius: 10px;
  font-size: 12.5px;
  color: var(--text-secondary);
}

/* 移除确认弹窗正文 */
.rm-form {
  display: flex;
  flex-direction: column;
  gap: 12px;
  padding: 2px 4px;
}

.rm-lead {
  font-size: 14px;
  font-weight: 600;
  color: var(--text-primary);
}

.rm-body {
  font-size: 12.5px;
  line-height: 1.8;
  color: var(--text-secondary);
}

.rm-err {
  color: var(--danger);
  font-size: 12px;
}
</style>
