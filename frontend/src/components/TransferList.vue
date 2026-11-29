<script setup lang="ts">
/**
 * 传输任务列表（右栏「传输」页与设置里的「文件传输」共用）。
 *
 * 采用紧凑表格式布局：每个任务一行，进度以百分比文字展示，
 * 速率 / ETA / 已传字节放在同一行的次要信息里，不单独占行。
 */
import { computed } from "vue";

import Icon from "./Icon.vue";
import { getApi } from "../api";
import type { TransferJob } from "../api/types";
import { canCancel, canPause, isActive, isPaused, isWaiting } from "../stores/transfer";
import { usePeersStore } from "../stores/peers";
import { useUiStore } from "../stores/ui";
import {
  etaText,
  fileSize,
  isSending,
  speedText,
  transferStatus,
  transferredBytes,
} from "../utils/format";

const props = withDefaults(
  defineProps<{
    jobs: TransferJob[];
    /** 是否显示「对方」名字（全局列表需要，单会话面板不需要）。 */
    showPeer?: boolean;
  }>(),
  { showPeer: false },
);

const peers = usePeersStore();
const ui = useUiStore();

/** 在系统文件管理器里定位已传输的文件（Windows/macOS 会选中文件本身）。 */
async function reveal(path: string): Promise<void> {
  try {
    await (await getApi()).revealFile(path);
  } catch (e: any) {
    // 最常见的原因：文件已被手动删除或移动
    ui.notify(String(e?.message ?? e) || "无法定位该文件");
  }
}

/** 立刻重试一条等待中的任务（不等退避，也不等对方上线）。 */
async function retry(j: TransferJob): Promise<void> {
  try {
    await (await getApi()).retryTransfer(j.jobId);
  } catch (e: any) {
    ui.notify(String(e?.message ?? e) || "重试失败");
  }
}

/**
 * 取消一条任务（等待中 / 排队中 / 正在传 / 已暂停都走这里）。
 *
 * 后端对「正在传」的取消不是假动作：它给发送路径发中断点，由那条路径干净
 * 退出并落 cancelled，半截临时文件保留 —— 下次重发仍按位图续传。
 *
 * 只有一种会被拒：接收侧的任务（后端只允许取消本机发出的），以及仓储写着
 * 「在传」但实际没有在跑的 goroutine 的崩溃陈行。两者的错误文案原样透给用户。
 */
async function cancel(j: TransferJob): Promise<void> {
  try {
    await (await getApi()).cancelTransfer(j.jobId);
  } catch (e: any) {
    ui.notify(String(e?.message ?? e) || "取消失败");
  }
}

/**
 * 暂停一条正在传输的任务。
 *
 * 后端会把进度与半截文件原样保留，并给对端发一条 FILE_PAUSE 让它一起停下
 * —— 只有本机停下的话，对端界面会挂在一个永远不动的「传输中」上。
 */
async function pause(j: TransferJob): Promise<void> {
  try {
    await (await getApi()).pauseTransfer(j.jobId);
  } catch (e: any) {
    ui.notify(String(e?.message ?? e) || "暂停失败");
  }
}

/**
 * 恢复一条已暂停的任务。
 *
 * 「对方已暂停」不是失败而是提示：对方一点恢复，后端会自动继续，
 * 所以这里原样把后端的话转给用户，不要自己改写文案（改了就对不上）。
 */
async function resume(j: TransferJob): Promise<void> {
  try {
    await (await getApi()).resumeTransfer(j.jobId);
  } catch (e: any) {
    ui.notify(String(e?.message ?? e) || "恢复失败");
  }
}

/** 进行中的排前面，其余按更新时间倒序 —— 用户关心的是「还在跑的」。 */
const ordered = computed(() =>
  [...props.jobs].sort((a, b) => {
    const aa = isActive(a.status) ? 0 : 1;
    const bb = isActive(b.status) ? 0 : 1;
    if (aa !== bb) return aa - bb;
    return b.updatedAt - a.updatedAt;
  }),
);

const running = computed(
  () => props.jobs.filter((j) => isActive(j.status)).length,
);

function percentOf(j: TransferJob): number {
  return Math.max(0, Math.min(100, j.percent || 0));
}

/**
 * 行上显示的名字。
 *
 * 文件夹批次里【必须】显示相对路径：同一张文件夹里的 a/dup.txt 与 b/dup.txt
 * 只显示文件名就变成两行一模一样的东西，用户没法判断是哪一行。
 * 目录条目补一个尾斜杠 —— 它与同名的空文件在列表里长得完全一样。
 */
function nameOf(j: TransferJob): string {
  if (j.relPath) return `${j.relPath}${j.isDir ? "/" : ""}`;
  return j.fileName || "";
}

/**
 * 已传字节数。
 *
 * 必须由字节口径算（transferredBytes），不能像以前那样把 DTO 的 completed
 * 直接喂给 fileSize()：那个字段是【已确认的分块数】，所以 15MB 的文件
 * 会显示成「30 B / 15 MB」。
 */
function doneBytes(j: TransferJob): number {
  return transferredBytes(j.fileSize, percentOf(j), j.status === "done");
}

/**
 * 「续传自 XX%」的文案；没有起点（从头传）时返回空串。
 *
 * 不足 1% 也当没有：一条从 0.4% 接上的任务，显示「续传自 0%」比不显示更让人
 * 困惑 —— 那个数字看起来像出错，而它想说的只是「没从头发」。
 */
function resumeText(j: TransferJob): string {
  const pct = Math.round(j.resumeFromPercent || 0);
  return pct >= 1 ? `续传自 ${pct}%` : "";
}
</script>

<template>
  <div class="wrap">
    <div v-if="!ordered.length" class="empty">
      <div class="empty-title">还没有传输记录</div>
      <div>在与某人的聊天里点「回形针」或把文件拖进聊天区即可发起。</div>
    </div>

    <template v-else>
      <div v-if="running" class="sum">
        <Icon name="activity" :size="13" />
        <span>{{ running }} 个任务进行中</span>
      </div>

      <div class="rows">
        <div
          v-for="j in ordered"
          :key="j.jobId"
          class="row"
          :class="{ err: !!j.error }"
        >
          <div class="top">
            <span class="dir" :class="isSending(j.direction) ? 'up' : 'down'">
              <Icon
                :name="isSending(j.direction) ? 'upload' : 'download'"
                :size="13"
              />
            </span>

            <div class="name nowrap" :title="j.error || nameOf(j)">
              {{ nameOf(j) || "正在获取文件名…" }}
            </div>

            <!-- 续传起点（规格 FR-06-1）。放在文件名这一行而不是下面那行数字里：
                 文件名的盒子本来就带省略号，多一个标记它先让步；
                 下面那行在 330px 的右栏里已经很挤，再加就会压到进度与按钮。 -->
            <span
              v-if="resumeText(j)"
              class="tag"
              title="这条任务从上次中断处继续，不是从头开始"
            >
              {{ resumeText(j) }}
            </span>
            <!-- 经服务器转发（C-06）：必须让用户看见这条不是点对点的 ——
                 它会占用服务器带宽、有限速。与「续传」标记同一个位置，
                 两者不会同时出现（续传是本机状态，中继是链路状态）。 -->
            <span
              v-if="j.viaRelay"
              class="tag"
              title="这次传输经服务端转发：占用服务器带宽，且受服务端限速"
            >
              经服务器
            </span>
          </div>

          <div class="bottom">
            <div class="info nowrap">
              <span v-if="showPeer">{{ peers.nameOf(j.peerId) }}</span>
              <span v-if="j.fileSize" class="mono"
                >{{ fileSize(doneBytes(j)) }} / {{ fileSize(j.fileSize) }}</span
              >
              <span
                v-if="isActive(j.status) && speedText(j.speed)"
                class="nowrap"
                >{{ speedText(j.speed)
                }}<template v-if="etaText(j.etaMs)">
                  · {{ etaText(j.etaMs) }}</template
                ></span
              >
            </div>

            <span class="spacer" />

            <span class="pct" :class="{ dim: !isActive(j.status) }">
              {{ isActive(j.status) ? percentOf(j).toFixed(0) + "%" : "" }}
            </span>

            <span class="tag" :class="transferStatus(j.status, j.waitReason).cls">
              {{ transferStatus(j.status, j.waitReason).text }}
            </span>

            <!-- 末尾固定两个槽位，保证各行右侧对齐。
                 左槽放「主操作」，四种互斥情形各占一种：等待→立即重试、
                 已完成→定位文件、在传→暂停、已暂停→恢复。
                 右槽放「取消」：只有本机发出且未结束的任务才有，因此它会与
                 上面任意一种并存（例如「在传」一行是 [暂停][取消]）。 -->
            <button
              v-if="isWaiting(j)"
              class="reveal"
              title="立即重试（不等退避，也不等对方上线）"
              aria-label="立即重试"
              @click="retry(j)"
            >
              <Icon name="refresh" :size="13" />
            </button>
            <button
              v-else-if="j.status === 'done' && j.localPath"
              class="reveal"
              :title="`定位到：${j.localPath}`"
              aria-label="在文件管理器中显示该文件"
              @click="reveal(j.localPath)"
            >
              <Icon name="folder" :size="13" />
            </button>
            <button
              v-else-if="canPause(j)"
              class="reveal"
              title="暂停传输（进度与半截文件保留）"
              aria-label="暂停传输"
              @click="pause(j)"
            >
              <Icon name="pause" :size="13" />
            </button>
            <button
              v-else-if="isPaused(j)"
              class="reveal"
              title="恢复传输"
              aria-label="恢复传输"
              @click="resume(j)"
            >
              <Icon name="play" :size="13" />
            </button>
            <span v-else class="reveal-ph" />

            <button
              v-if="canCancel(j)"
              class="reveal danger"
              title="取消传输（半截文件保留，重新发送时可续传）"
              aria-label="取消传输"
              @click="cancel(j)"
            >
              <Icon name="x" :size="13" />
            </button>
            <span v-else class="reveal-ph" />
          </div>
        </div>
      </div>
    </template>
  </div>
</template>

<style scoped>
.wrap {
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.sum {
  display: flex;
  align-items: center;
  gap: 6px;
  color: var(--text-secondary);
  font-family: var(--font-mono);
  font-size: var(--fs-sm);
}

.rows {
  display: flex;
  flex-direction: column;
}

/* 表格式行：上下两行 —— 第一行「图标 + 文件名」，第二行其余信息。
   细分隔线代替卡片阴影，整行仍然矮而密。 */
.row {
  display: flex;
  flex-direction: column;
  gap: 2px;
  padding: 7px 8px;
  border-radius: var(--r-sm);
  font-size: var(--fs-xs);
  color: var(--text-secondary);
}

.top {
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
}

/* 左边留出图标宽度，让第二行与文件名左对齐。 */
.bottom {
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
  padding-left: 28px;
}

.spacer {
  flex: 1 1 auto;
}

.row + .row {
  border-top: 1px solid var(--divider);
}

.row.err {
  color: var(--danger);
}

/* 方向徽标：上传 = 中性（往外发是自己主动的事），
   下载 = 强调色（收到东西是「好」的结果）。 */
.dir {
  display: flex;
  align-items: center;
  justify-content: center;
  flex: 0 0 auto;
  width: 20px;
  height: 20px;
  border-radius: var(--r-xs);
}

.dir.up {
  background: var(--bg-elevated);
  color: var(--text-secondary);
}

.dir.down {
  background: var(--accent-soft);
  color: var(--accent);
}

.name {
  flex: 1 1 auto;
  min-width: 0;
  font-size: var(--fs-sm);
  font-weight: 500;
  color: var(--text-primary);
}

.info {
  flex: 0 1 auto;
  display: flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
  color: var(--text-muted);
}

.pct {
  flex: 0 0 38px;
  text-align: right;
  font-variant-numeric: tabular-nums;
  font-weight: 500;
  color: var(--text-primary);
}

.pct.dim {
  color: var(--text-muted);
}

.reveal {
  flex: 0 0 auto;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 20px;
  height: 20px;
  padding: 0;
  border-radius: var(--r-xs);
  background: transparent;
  color: var(--text-secondary);
  transition:
    background var(--dur-1) var(--ease),
    color var(--dur-1) var(--ease);
}

.reveal:hover {
  background: var(--bg-hover);
  color: var(--accent);
}

/* 取消是破坏性操作：同一行里它与「暂停」并排，悬停颜色必须能分开 ——
   两个按钮都变强调色的话，用户分不清哪个是「停下」哪个是「作废」。 */
.reveal.danger:hover {
  color: var(--danger);
}

/* 占位：与按钮等宽，保证各行末尾对齐。 */
.reveal-ph {
  flex: 0 0 20px;
}

.nowrap {
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
</style>
