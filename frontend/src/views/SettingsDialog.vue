<script setup lang="ts">
/**
 * 系统一级内嵌页：设置 / 调试面板 / 文件传输（B3 / B10 合并壳，布局对齐共享一级页）。
 *
 * 与共享中心（B9）同一层级：保留最左 64px 窄轨，只替换窄轨右侧的会话列、聊天区与检查器，
 * 不使用 Teleport，也不是覆盖整窗的 fixed 浮层。页头结构参照 B3：
 *   - 左侧：当前页标题 + 副标题；
 *   - 居中：设置 / 调试面板 / 文件传输 三枚分段胶囊页签；
 *   - 右侧：32×32 关闭按钮（Esc 亦可关闭，走快捷键派发器层栈）。
 *
 * 「设置」页签内为 B3 的左分类栏 + 右配置区 + 底条保存；「调试面板」与「文件传输」
 * 铺在纸底上。三页之间用 v-show 切换，保留设置草稿、分类位置与调试滚动状态。
 */
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'

import Icon from '../components/Icon.vue'
import { pushHotkeyLayer } from '../hotkeys/dispatcher'
import { useUiStore } from '../stores/ui'
import DebugPanel from './DebugPanel.vue'
import SettingsView from './SettingsView.vue'
import TransferView from './TransferView.vue'

const ui = useUiStore()

type DialogTab = 'settings' | 'debug' | 'transfers'

const tabs: { key: DialogTab; label: string }[] = [
  { key: 'settings', label: '设置' },
  { key: 'debug', label: '调试面板' },
  { key: 'transfers', label: '文件传输' }
]

const active = computed<DialogTab>(() => {
  if (ui.panel === 'debug' || ui.panel === 'transfers') return ui.panel
  return 'settings'
})

const META: Record<DialogTab, { title: string; subtitle: string }> = {
  settings: {
    title: '设置',
    subtitle: '标了圆点的分类（网络）改完需重启应用才生效'
  },
  debug: {
    title: '调试面板',
    subtitle: 'P2P 排障靠的是「看见」，不是「猜」'
  },
  transfers: {
    title: '文件传输',
    subtitle: '全部任务（含接收）的全局记录 · 发送入口在聊天区，或直接把文件拖进会话'
  }
}

const meta = computed(() => META[active.value])

const pageEl = ref<HTMLElement | null>(null)
let popLayer: (() => void) | null = null

onMounted(() => {
  popLayer = pushHotkeyLayer({ onEsc: () => ui.closePanel() })
  pageEl.value?.focus()
})

onBeforeUnmount(() => {
  popLayer?.()
  popLayer = null
})
</script>

<template>
  <section
    ref="pageEl"
    class="sys-inline-page"
    :class="`sys-inline-page--${active}`"
    role="region"
    :aria-label="meta.title"
    tabindex="-1"
  >
    <header class="top-bar">
      <div class="tl">
        <h2>{{ meta.title }}</h2>
        <p>{{ meta.subtitle }}</p>
      </div>

      <nav class="top-tabs" aria-label="切换功能页面">
        <button
          v-for="t in tabs"
          :key="t.key"
          type="button"
          :class="{ on: active === t.key }"
          :aria-current="active === t.key ? 'page' : undefined"
          @click="ui.openPanel(t.key)"
        >
          {{ t.label }}
        </button>
      </nav>

      <button class="close-btn" type="button" title="返回聊天 (Esc)" aria-label="返回聊天" @click="ui.closePanel()">
        <Icon name="x" :size="16" />
      </button>
    </header>

    <div class="sys-body">
      <div v-show="active === 'settings'" class="body-slot body-slot--settings">
        <SettingsView />
      </div>

      <div v-show="active === 'debug'" class="body-slot body-slot--pad">
        <DebugPanel />
      </div>

      <div v-show="active === 'transfers'" class="body-slot body-slot--transfer">
        <div class="transfer-card">
          <TransferView />
        </div>
      </div>
    </div>
  </section>
</template>

<style scoped>
.sys-inline-page {
  display: flex;
  flex-direction: column;
  min-width: 0;
  min-height: 0;
  height: 100%;
  overflow: hidden;
  background: var(--bg-base);
  outline: none;
}

/* B3 TopBar：与共享一级页同为白底通栏页头 */
.top-bar {
  position: relative;
  flex: 0 0 auto;
  height: 76px;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 16px;
  padding: 0 24px;
  background: var(--bg-panel);
  border-bottom: 1px solid var(--divider);
}

.tl {
  min-width: 0;
  max-width: 32%;
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.tl h2 {
  margin: 0;
  font-family: var(--font-display);
  font-size: 20px;
  font-weight: 700;
  line-height: 28px;
  color: var(--text-primary);
}

.tl p {
  margin: 0;
  font-size: 11.5px;
  line-height: 16px;
  color: var(--text-secondary);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

/* 居中三页签胶囊槽：圆角 12、3px 内缩、选中片浮起并染主绿 */
.top-tabs {
  position: absolute;
  left: 50%;
  top: 50%;
  transform: translate(-50%, -50%);
  display: flex;
  align-items: center;
  gap: 4px;
  padding: 3px;
  border-radius: 12px;
  background: color-mix(in oklch, var(--accent) 8%, var(--bg-sunken));
}

.top-tabs button {
  height: 32px;
  padding: 0 18px;
  border-radius: 9px;
  font-size: 13px;
  font-weight: 500;
  color: var(--text-secondary);
  white-space: nowrap;
  transition: background var(--dur-1) var(--ease), color var(--dur-1) var(--ease);
}

.top-tabs button:hover:not(.on) {
  color: var(--text-primary);
}

.top-tabs button.on {
  background: var(--bg-panel);
  color: var(--accent-strong);
  font-weight: 600;
  box-shadow: 0 1px 4px rgb(24 38 30 / 0.1);
}

.close-btn {
  flex: 0 0 auto;
  width: 32px;
  height: 32px;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  border-radius: 10px;
  background: var(--bg-sunken);
  color: var(--text-secondary);
  transition: background var(--dur-1) var(--ease), color var(--dur-1) var(--ease);
}

.close-btn:hover {
  background: var(--accent-soft);
  color: var(--accent-strong);
}

.sys-body {
  flex: 1 1 auto;
  min-height: 0;
  display: flex;
  flex-direction: column;
  background: var(--bg-base);
}

.body-slot {
  flex: 1 1 auto;
  min-height: 0;
}

.body-slot--settings {
  display: flex;
  flex-direction: column;
}

.body-slot--settings > * {
  flex: 1 1 auto;
  min-height: 0;
}

.body-slot--pad {
  padding: 18px 24px 22px;
  overflow: hidden;
}

.body-slot--transfer {
  display: flex;
  flex-direction: column;
  padding: 18px 24px 22px;
  overflow: hidden;
}

.transfer-card {
  flex: 1 1 auto;
  min-height: 0;
  display: flex;
  flex-direction: column;
  border: 1px solid var(--divider);
  border-radius: 16px;
  background: var(--bg-panel);
  overflow: hidden;
}

.transfer-card > * {
  flex: 1 1 auto;
  min-height: 0;
}

/* 窄屏时顶栏标题与居中胶囊页签让位给页签，副标题先收 */
@media (max-width: 960px) {
  .tl {
    max-width: none;
  }

  .tl p {
    display: none;
  }

  .top-tabs {
    position: static;
    transform: none;
    margin-left: auto;
  }
}
</style>
