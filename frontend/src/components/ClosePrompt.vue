<script setup lang="ts">
/**
 * 「关闭窗口」确认框。
 *
 * 只在【没有勾选】「关闭时最小化到托盘」时出现（那是默认状态）：
 * 外壳拦住关闭按钮、发事件过来，这里给两个明确的出口 ——
 * 收进托盘（后台继续收消息）或退出程序。
 *
 * 三个细节值得记下来：
 *  1. 默认动作是【退出】。需求如此，也在文案里写清楚剩余秒数，
 *     不然「数到 0 程序自己没了」会显得像个崩溃。
 *  2. Esc / 点遮罩 = 执行默认动作（退出），不是「取消」。
 *     取消（= 什么都不发生）会让窗口回到「关不掉」的状态，正是要避免的。
 *  3. 按钮的禁用只防连点，不防后端：真正的超时由 Go 侧兜底，
 *     因此这里哪怕被卡住，程序也一定会在 10 秒后退出。
 */
import { computed, onBeforeUnmount, ref, watch } from 'vue'

import Icon from './Icon.vue'
import { getApi } from '../api'
import { pushHotkeyLayer } from '../hotkeys/dispatcher'
import { useUiStore } from '../stores/ui'

const ui = useUiStore()

const visible = computed(() => ui.closePromptDeadline > 0)
const now = ref(Date.now())
const totalMs = ref(1)
const working = ref(false)

/** 剩余毫秒（负数归零）。 */
const remainMs = computed(() => Math.max(0, ui.closePromptDeadline - now.value))

/** 剩余秒数（向上取整：显示 1 时就该让人觉得「还有一点时间」）。 */
const remainSec = computed(() => Math.ceil(remainMs.value / 1000))

const progress = computed(() => {
  if (totalMs.value <= 0) return 0
  return Math.min(100, Math.max(0, (remainMs.value / totalMs.value) * 100))
})

let timer: number | undefined
let settled = false

function stopTimer(): void {
  if (timer !== undefined) {
    window.clearInterval(timer)
    timer = undefined
  }
}

async function finish(action: 'tray' | 'quit'): Promise<void> {
  if (settled) return
  settled = true
  working.value = true
  stopTimer()
  try {
    const api = await getApi()
    await api.resolveClose(action)
  } catch {
    // 后端可能已经按超时自己处理掉了：这里失败不值得再弹一个错误框
  } finally {
    ui.clearClosePrompt()
    working.value = false
    settled = false
  }
}

/**
 * 独占 Esc 层。
 *
 * 关闭询问弹出时底下可能还压着设置页等弹层；不独占的话同一次 Esc
 * 会既结算了关闭、又顺手关掉一个面板 —— 用户看到的是「莫名其妙少了一层」。
 */
let popLayer: (() => void) | null = null

watch(
  visible,
  (v) => {
    if (v) {
      now.value = Date.now()
      totalMs.value = Math.max(1, ui.closePromptDeadline - now.value)
      settled = false
      stopTimer()
      timer = window.setInterval(() => {
        now.value = Date.now()
        // 数到 0 就执行默认动作。后端的超时会同时到期，谁先到都行：
        // resolveClose 在没人在等时是静默 no-op。
        if (now.value >= ui.closePromptDeadline) void finish('quit')
      }, 100)
      if (!popLayer) {
        popLayer = pushHotkeyLayer({ exclusive: true, onEsc: () => void finish('quit') })
      }
      return
    }
    stopTimer()
    popLayer?.()
    popLayer = null
  },
  { immediate: true }
)

onBeforeUnmount(() => {
  stopTimer()
  popLayer?.()
  popLayer = null
})
</script>

<template>
  <Teleport to="body">
    <div v-if="visible" class="overlay" @click.self="finish('quit')">
      <section class="card anim-pop" role="dialog" aria-modal="true" aria-labelledby="cp-title">
        <header class="head">
          <div class="badge"><Icon name="power" :size="16" /></div>
          <div class="titles">
            <h2 id="cp-title">要关闭窗口吗？</h2>
            <p class="faint">收进托盘后仍会接收新消息；退出则结束程序。</p>
          </div>
        </header>

        <div class="body">
          <p class="lead">
            选择「最小化到托盘」后，蜂群继续在后台运行，有新消息仍会提示；
            选择「退出程序」会结束进程，正在发送或接收的文件将中断。
          </p>
          <p class="hint">
            若不做选择，<b>{{ remainSec }}</b> 秒后将自动退出程序。
          </p>
          <div class="bar" aria-hidden="true"><i :style="{ width: progress + '%' }" /></div>
        </div>

        <footer class="foot">
          <button class="btn btn-soft" :disabled="working" @click="finish('quit')">退出程序</button>
          <button class="btn btn-primary" :disabled="working" @click="finish('tray')">
            最小化到托盘
          </button>
        </footer>
      </section>
    </div>
  </Teleport>
</template>

<style scoped>
.overlay {
  position: fixed;
  inset: 0;
  z-index: 130;
  display: flex;
  align-items: center;
  justify-content: center;
  background: color-mix(in oklch, var(--bg-sunken) 62%, transparent);
  animation: sl-fade var(--dur-2) var(--ease) both;
}

.card {
  width: 430px;
  max-width: calc(100vw - 48px);
  display: flex;
  flex-direction: column;
  background: var(--bg-panel);
  border: 1px solid var(--divider-strong);
  border-radius: var(--r-lg);
  box-shadow: var(--shadow-lg);
  overflow: hidden;
}

.head {
  display: flex;
  align-items: flex-start;
  gap: 10px;
  padding: 16px 16px 12px 18px;
  border-bottom: 1px solid var(--divider);
}

.badge {
  display: grid;
  place-items: center;
  width: 30px;
  height: 30px;
  flex: 0 0 auto;
  border-radius: var(--r-md);
  background: var(--accent-soft);
  color: var(--accent);
}

.titles {
  flex: 1 1 auto;
  min-width: 0;
}

h2 {
  margin: 0;
  font-family: var(--font-display);
  font-size: var(--fs-lg);
  font-weight: 600;
  letter-spacing: -0.01em;
}

.titles p {
  margin: 3px 0 0;
  font-size: var(--fs-xs);
  overflow-wrap: anywhere;
}

.body {
  padding: 14px 18px 12px;
}

.lead {
  margin: 0;
  font-size: var(--fs-sm);
  line-height: 1.65;
  color: var(--text-secondary);
}

.hint {
  margin: 10px 0 0;
  font-size: var(--fs-xs);
  line-height: 1.6;
  color: var(--text-muted);
}

.hint b {
  color: var(--text);
  font-variant-numeric: tabular-nums;
}

/* 一条会缩回去的进度条：比纯数字更能表达「时间在走」。 */
.bar {
  margin-top: 10px;
  height: 4px;
  border-radius: 2px;
  background: var(--bg-sunken);
  overflow: hidden;
}

.bar i {
  display: block;
  height: 100%;
  border-radius: 2px;
  background: var(--accent);
  transition: width 0.1s linear;
}

.foot {
  display: flex;
  justify-content: flex-end;
  gap: 8px;
  padding: 12px 18px 14px;
  border-top: 1px solid var(--divider);
}
</style>
