<script setup lang="ts">
/**
 * 右栏：资料 ⇄ 传输进度。
 *
 * 自动切换的规则（这是本次改版的核心交互）：
 *   - 默认显示「资料」；
 *   - 一旦当前会话产生进行中的传输，自动切到「传输」；
 *   - 传输结束【不】自动切回资料 —— 用户刚发完文件就被顶回资料页，
 *     等于这次传输的结果他一眼都没看到（小文件尤其明显：一闪就过去了）；
 *   - 用户手动切到「资料」后就不再抢 —— 除非用户自己又发起了一次传输。
 *
 * 第 4 条是关键：进度条把人正在看的资料顶掉是很难受的，
 * 但用户主动点了发送却又看不到进度，同样难受。区分「自动」与「主动」即可。
 */
import { computed, watch } from 'vue'

import ContactCard from './ContactCard.vue'
import Icon from './Icon.vue'
import TransferList from './TransferList.vue'
import { useChatStore } from '../stores/chat'
import { useGroupStore } from '../stores/group'
import { usePeersStore } from '../stores/peers'
import { isActive, useTransferStore } from '../stores/transfer'
import { useUiStore } from '../stores/ui'
import { useFileSend } from '../composables/useFileSend'

const chat = useChatStore()
const peers = usePeersStore()
const groups = useGroupStore()
const transfers = useTransferStore()
const ui = useUiStore()
const { attach } = useFileSend()

const conv = computed(() => chat.activeConversation)
const isGroup = computed(() => chat.activeIsGroup)
const peerId = computed(() => chat.activePeerId)

const peer = computed(() => (peerId.value ? peers.byId(peerId.value) : undefined))
const group = computed(() =>
  conv.value?.kind === 'group' ? groups.groups.find((g) => g.groupId === conv.value?.convId) : undefined
)

/** 群聊里收发文件是各成员会话各自点对点进行的，右侧「传输」页按单个对端汇总，故群聊不做该页。 */
const canTransfer = computed(() => !isGroup.value && !!peerId.value)

const jobs = computed(() => (peerId.value ? transfers.forPeer(peerId.value) : []))
const running = computed(() => jobs.value.filter((j) => isActive(j.status)).length)

/** 群聊 / 无会话时强制停在资料页。 */
const mode = computed(() => (canTransfer.value ? ui.sideMode : 'info'))

watch(
  () => chat.activeConvId,
  () => ui.resetSide(running.value > 0)
)

watch(
  running,
  (n) => {
    if (!canTransfer.value || ui.pinned) return
    // 只接管一次，不负责把面板还回去。
    if (n > 0) ui.focusTransfer()
  },
  { immediate: true }
)
</script>

<template>
  <section class="side">
    <!-- 抽屉头：标题 + 显式收起按钮。收起后由聊天区顶栏的「详情与传输」按钮重新打开，
         因此宽屏与窄屏覆盖态（A-R1 / A-R2）共用同一个入口。 -->
    <div class="drawer-head">
      <span class="drawer-title">{{ isGroup ? '群信息' : '详情与传输' }}</span>
      <button
        class="icon-btn mini-close"
        title="收起详情面板"
        aria-label="收起详情面板"
        @click="ui.closeSide()"
      >
        <Icon name="x" :size="16" />
      </button>
    </div>

    <!-- 「资料 / 传输」分段页签（传输页仅在单聊可用时显示，与源码口径一致） -->
    <div class="seg-tabs" role="tablist" aria-label="资料与传输切换">
      <button
        class="seg-btn"
        role="tab"
        :aria-selected="mode === 'info'"
        :class="{ on: mode === 'info' }"
        @click="ui.focusInfo()"
      >
        资料
      </button>
      <button
        v-if="canTransfer"
        class="seg-btn"
        role="tab"
        :aria-selected="mode === 'transfer'"
        :class="{ on: mode === 'transfer' }"
        @click="ui.focusTransfer()"
      >
        传输
        <span v-if="running" class="count">{{ running }}</span>
      </button>
    </div>

    <div class="side-body scroll">
      <div v-if="!conv" class="empty">
        <div class="empty-title">未选择会话</div>
        <div>选中左侧的联系人后，这里会显示对方的资料与传输进度。</div>
      </div>

      <ContactCard
        v-else-if="mode === 'info'"
        :conv-id="conv.convId"
        :peer="peer"
        :group="group"
        @send-file="attach"
      />

      <!-- 空态由 TransferList 自己画：右栏不再保留第二套空态文案，
           否则 job 到达前的那一帧会闪出一句不同的提示。 -->
      <TransferList v-else :jobs="jobs" />
    </div>
  </section>
</template>

<style scoped>
.side {
  position: relative;
  display: flex;
  flex-direction: column;
  height: 100%;
  min-height: 0;
  min-width: 0;
  background: var(--bg-base);
  border-left: 1px solid var(--divider);
}

.drawer-head {
  flex: 0 0 auto;
  display: flex;
  align-items: center;
  justify-content: space-between;
  height: var(--head-h);
  padding: 4px 16px 0 20px;
  border-bottom: 0;
}

.drawer-title {
  font-family: var(--font-body);
  font-size: 16px;
  font-weight: 700;
  color: var(--text-primary);
}

.mini-close {
  width: 28px;
  height: 28px;
  border-radius: 50%;
  color: var(--text-secondary);
}

.mini-close:hover {
  border-radius: 50%;
}

.seg-tabs {
  flex: 0 0 auto;
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 4px;
  margin: 10px 16px 2px;
  padding: 4px;
  border-radius: 12px;
  background: var(--bg-sunken);
}

/* 只有「资料」一个页签时也撑满整行，不塌半边 */
.seg-btn:only-child {
  grid-column: 1 / -1;
}

.seg-btn {
  height: 32px;
  border-radius: 9px;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  gap: 6px;
  font-size: 13px;
  font-weight: 500;
  color: var(--text-secondary);
  transition: background var(--dur-1) var(--ease), color var(--dur-1) var(--ease),
    box-shadow var(--dur-1) var(--ease);
}

.seg-btn:hover:not(.on) {
  color: var(--text-primary);
}

.seg-btn.on {
  background: var(--bg-panel);
  color: var(--accent-strong);
  font-weight: 600;
  box-shadow: 0 1px 4px rgb(24 38 30 / 0.08);
}

.seg-btn .count {
  min-width: 18px;
  padding: 0 5px;
  border-radius: 999px;
  background: var(--accent-soft);
  color: var(--accent-strong);
  font-size: 11px;
  line-height: 18px;
}

.side-body {
  flex: 1 1 auto;
  min-height: 0;
}
</style>
