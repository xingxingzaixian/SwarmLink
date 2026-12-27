<script setup lang="ts">
/**
 * 调试面板（弹层的「调试」页）。
 *
 * P2P 的失败往往是「谁都没报错，但事情没发生」。把内部事件流摊开给用户看，
 * 是把这类问题从「猜」变成「看」的最短路径 —— 投入产出比极高。
 *
 * 改成弹层内容后【不删任何信息】：只把原来的顶栏按钮下移成工具条，
 * 统计区从常驻改为可折叠（它首屏有用，之后就是占地方）。
 */
import { computed, ref, watch } from 'vue'

import Icon from '../components/Icon.vue'
import { useDebugStore } from '../stores/debug'
import { usePeersStore } from '../stores/peers'
import { useTransferStore } from '../stores/transfer'
import { clockTime } from '../utils/format'

const debug = useDebugStore()
const peers = usePeersStore()
const transfers = useTransferStore()

const showSummary = ref(true)
const stick = ref(true)

const diag = computed(() => peers.diag)

/** 与常驻连接数并列展示：诊断面板的价值就是把这两条断言摆在明面上。 */
const activeTransfers = computed(() => transfers.activeJobs.length)

async function refreshDiag(): Promise<void> {
  await Promise.all([peers.refresh(), transfers.refresh()])
}

// 事件流跟随底部，但要尊重用户往上翻的动作
const stream = ref<HTMLElement | null>(null)

function onScroll(): void {
  const el = stream.value
  if (!el) return
  stick.value = el.scrollHeight - el.scrollTop - el.clientHeight < 40
}

watch(
  () => debug.events.length,
  () => {
    if (!stick.value) return
    void Promise.resolve().then(() => {
      const el = stream.value
      if (el) el.scrollTop = el.scrollHeight
    })
  }
)
</script>

<template>
  <div class="debug">
    <div class="bar">
      <button class="btn btn-soft bar-pill" title="重新拉取节点诊断与传输列表" @click="refreshDiag">
        <Icon name="refresh" :size="14" />刷新统计
      </button>
      <button class="btn btn-soft bar-pill" :class="{ 'pause-on': debug.paused }" title="暂停后新事件直接丢弃，不暂存补放" @click="debug.togglePause()">
        <Icon :name="debug.paused ? 'play' : 'pause'" :size="14" />
        {{ debug.paused ? '继续' : '暂停' }}
      </button>
      <button class="btn btn-soft bar-pill" @click="debug.clear()">
        <Icon name="x" :size="14" />清空
      </button>
      <span class="spacer" />
      <button class="summary-toggle" :class="{ 'summary-on': showSummary }" @click="showSummary = !showSummary">
        {{ showSummary ? '隐藏主题统计' : '显示主题统计' }}
      </button>
    </div>

    <div v-if="diag" class="stats">
      <div class="stat-row">
        <div class="stat">
          <span class="k">节点</span>
          <span class="v">{{ diag.peersTotal }}</span>
          <span class="u">在线 {{ diag.peersOnline }}</span>
        </div>
        <div class="stat">
          <span class="k">常驻连接</span>
          <!-- ADR-009 的可观测断言：空闲时应为 0 -->
          <span class="v">{{ diag.activeSessions }}</span>
          <span class="u">空闲应为 0</span>
        </div>
        <div class="stat">
          <span class="k">活跃传输</span>
          <span class="v">{{ activeTransfers }}</span>
        </div>
      </div>

      <div class="stat-row stat-row--wide">
        <div class="stat wide" :class="{ full: !diag.seedDetails?.length }">
          <span class="k">网卡</span>
          <span class="v mono" :title="diag.interfaceSummary?.join('、')">{{ diag.interfaceSummary?.join('、') || '—' }}</span>
        </div>
        <div v-if="diag.seedDetails?.length" class="stat wide">
          <span class="k">种子</span>
          <div class="seeds">
            <span v-for="s in diag.seedDetails" :key="s.addr" class="seed mono">
              {{ s.addr }}
              <span class="tag" :class="s.failCount > 0 ? 'err' : 'ok'">
                {{ s.failCount > 0 ? `失败 ${s.failCount}` : '正常' }}
              </span>
            </span>
          </div>
        </div>
      </div>
    </div>

    <div v-if="showSummary" class="summary">
      <div v-if="!debug.summary.length" class="faint srow">（暂无事件）</div>
      <div v-for="s in debug.summary" :key="s.topic" class="srow">
        <span class="mono nowrap">{{ s.topic }}</span>
        <span class="s-count mono">{{ s.count }}</span>
      </div>
    </div>

    <div class="stream-head">
      <span class="stream-title">实时事件流</span>
      <span v-if="debug.paused" class="tag warn">已暂停 · 新事件不写入</span>
      <span v-else class="faint stream-count mono">{{ debug.events.length }} 条</span>
    </div>

    <div ref="stream" class="stream scroll" @scroll="onScroll">
      <div v-if="!debug.events.length" class="empty">
        <div class="empty-title">事件流为空</div>
        <div>节点发现、握手、消息到达、传输进度都会实时出现在这里。</div>
      </div>
      <div v-for="(e, i) in debug.events" :key="i" class="event">
        <span class="t mono">{{ clockTime(e.at) }}</span>
        <span class="topic mono">{{ e.topic }}</span>
      </div>
    </div>
  </div>
</template>

<style scoped>
.debug {
  display: flex;
  flex-direction: column;
  gap: 12px;
  height: 100%;
  min-height: 0;
}

.bar {
  display: flex;
  align-items: center;
  gap: 8px;
  flex: 0 0 auto;
}

.bar-pill {
  border-radius: 999px;
  background: var(--accent-soft);
  border-color: transparent;
  color: var(--accent-strong);
  padding: 0 14px;
}

.bar-pill:hover:not(:disabled) {
  background: color-mix(in oklch, var(--accent) 18%, var(--bg-panel));
  border-color: transparent;
  color: var(--accent-strong);
}

.bar-pill.pause-on {
  background: var(--warn-soft);
  color: var(--warn);
}

.summary-toggle {
  height: 32px;
  padding: 0 10px;
  border-radius: 8px;
  font-size: var(--fs-sm);
  font-weight: 500;
  color: var(--text-primary);
  background: transparent;
}

.summary-toggle:hover {
  background: var(--bg-sunken);
}

.spacer {
  flex: 1 1 auto;
}

.stats {
  display: flex;
  flex-direction: column;
  gap: 10px;
  flex: 0 0 auto;
}

.stat-row {
  display: grid;
  grid-template-columns: repeat(3, minmax(0, 1fr));
  gap: 10px;
}

.stat-row--wide {
  grid-template-columns: repeat(2, minmax(0, 1fr));
}

.stat {
  display: flex;
  flex-direction: column;
  gap: 3px;
  min-width: 0;
  min-height: 82px;
  padding: 12px 16px;
  border: 1px solid var(--divider);
  border-radius: 14px;
  background: var(--bg-panel);
}

.stat.wide {
  min-height: 62px;
  padding: 9px 14px;
}

.stat.wide.full {
  grid-column: 1 / -1;
}

.k {
  font-size: var(--fs-xs);
  color: var(--text-secondary);
}

.v {
  font-family: var(--font-display);
  font-size: var(--fs-2xl);
  font-weight: 600;
  line-height: 1.25;
  font-variant-numeric: tabular-nums;
}

.stat.wide .v {
  font-size: var(--fs-xs);
  font-weight: 400;
  line-height: 1.5;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.u {
  font-size: var(--fs-xs);
  color: var(--text-muted);
}

.u-warn {
  color: var(--warn);
}

.seeds {
  display: flex;
  flex-wrap: wrap;
  gap: 4px 12px;
}

.seed {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  font-size: var(--fs-xs);
  color: var(--text-primary);
}

.summary {
  display: flex;
  flex-direction: column;
  gap: 3px;
  flex: 0 0 auto;
  max-height: 140px;
  overflow-y: auto;
  margin: 0;
  padding: 8px 12px;
  border-radius: var(--r-md);
  background: var(--bg-panel);
  border: 1px solid var(--divider);
}

.srow {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 2px 2px;
  font-size: var(--fs-xs);
  color: var(--text-secondary);
}

.s-count {
  color: var(--text-muted);
  font-variant-numeric: tabular-nums;
}

.stream-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex: 0 0 auto;
  padding: 0 2px;
}

.stream-title {
  font-size: var(--fs-xs);
  font-weight: 600;
  color: var(--text-secondary);
}

.stream-count {
  font-size: var(--fs-xs);
}

.stream {
  flex: 1 1 auto;
  min-height: 0;
  padding: 8px 12px;
  border: 1px solid var(--divider);
  border-radius: var(--r-md);
  background: var(--bg-panel);
}

.stream .empty {
  height: 100%;
}

.event {
  display: flex;
  align-items: center;
  gap: 12px;
  padding: 3px 0;
  font-size: var(--fs-xs);
  line-height: 1.5;
}

.t {
  flex: 0 0 auto;
  color: var(--text-muted);
}

.topic {
  color: var(--text-secondary);
  word-break: break-all;
}
</style>
