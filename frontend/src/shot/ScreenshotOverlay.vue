<script setup lang="ts">
/**
 * 截屏覆盖层：一个独立的截屏工具。
 *
 * 这个组件跑在【覆盖层窗口】里 —— 那是后端开的一个铺满整块显示器的
 * 透明置顶窗口（每块屏一个）。它不依赖聊天界面，能力上自成一个工具：
 * 框选 → 调选区 → 标注 → 取色 → 完成。
 *
 * 完成后的去向仍然是「交回主窗口落进输入框草稿」（screenshot:ready 事件），
 * 这个外壳没有变；变的是选区与标注这两块的能力。
 *
 * 为什么选区与标注都在前端做（而不是在 Go 里）：
 *   - 同一套代码在 Windows / macOS / Linux 上通用，不用写三遍；
 *   - Canvas 2D 画矩形、箭头、文字、马赛克都是十几行的事，
 *     而在 Go 里做同样的事要动图像库。
 *
 * 坐标系（本组件里最重要的一件事）：
 *   - 画布的位图尺寸是【物理像素】（= 抓屏拿到的原始分辨率）；
 *   - 画布的 CSS 尺寸是【DIP 像素】（= 窗口尺寸）；
 *   - 两者之比就是 scaleFactor。
 *   所有内部坐标一律用物理像素存，鼠标坐标按 scaleFactor 换算回物理像素。
 *   混用两套坐标是这类界面最常见的「差几个像素」的来源。
 */
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { Clipboard } from '@wailsio/runtime'

import Icon from '../components/Icon.vue'
import { getApi } from '../api'
import { saveFile } from '../api/dialog'

// ---------------------------------------------------------------------------
// 类型
// ---------------------------------------------------------------------------

type Tool =
  | 'select'
  | 'rect'
  | 'ellipse'
  | 'line'
  | 'arrow'
  | 'pen'
  | 'highlight'
  | 'text'
  | 'mosaic'
  | 'blur'
  | 'number'
  | 'picker'

type Handle = 'nw' | 'n' | 'ne' | 'e' | 'se' | 's' | 'sw' | 'w'

interface Pt {
  x: number
  y: number
}

interface Rect {
  x: number
  y: number
  w: number
  h: number
}

interface Stroke {
  color: string
  width: number
}

type Annotation =
  | ({ kind: 'rect' } & Rect & Stroke)
  | ({ kind: 'ellipse' } & Rect & Stroke)
  | ({ kind: 'mosaic' } & Rect)
  | ({ kind: 'blur' } & Rect)
  | ({ kind: 'arrow' } & { x1: number; y1: number; x2: number; y2: number } & Stroke)
  | ({ kind: 'line' } & { x1: number; y1: number; x2: number; y2: number } & Stroke)
  | ({ kind: 'pen' } & { points: Pt[] } & Stroke)
  | ({ kind: 'highlight' } & { points: Pt[] } & Stroke)
  | ({ kind: 'text' } & { x: number; y: number; text: string; size: number; color: string })
  | ({ kind: 'number' } & { x: number; y: number; n: number; color: string })

/** 指针拖拽的状态机：新建选区 / 整体移动 / 控制点缩放。 */
type Drag =
  | { kind: 'select'; start: Pt }
  | { kind: 'move'; start: Pt; origin: Rect }
  | { kind: 'resize'; handle: Handle; start: Pt; origin: Rect }

// ---------------------------------------------------------------------------
// 状态
// ---------------------------------------------------------------------------

/** 本块显示器在整机里的序号（后端按序号抓屏与开窗）。 */
const displayIndex = Number(new URLSearchParams(window.location.search).get('display') ?? '0')

const bgRef = ref<HTMLCanvasElement | null>(null)
const annoRef = ref<HTMLCanvasElement | null>(null)
const magRef = ref<HTMLCanvasElement | null>(null)

/** 底图（抓屏得到的静态画面）。 */
const baseImg = ref<HTMLImageElement | null>(null)
/**
 * 干净底图（不含变暗遮罩）。
 *
 * 放大镜取色、马赛克取样都必须从这张图上取：bgRef 上叠着遮罩，
 * 在选区外取色会取到「被压暗的颜色」—— 那不是屏幕上的颜色。
 */
const clean = ref<HTMLCanvasElement | null>(null)
/** DIP → 物理像素的倍率。 */
const scale = ref(1)
/** 画布的物理像素尺寸。 */
const physW = ref(0)
const physH = ref(0)

/** 当前选区（物理像素）。null = 还没选。 */
const selection = ref<Rect | null>(null)
/** 正在进行的拖拽（null = 空闲）。 */
const drag = ref<Drag | null>(null)

/** 工具的真实状态（对外只暴露下面那个带 setter 的 computed）。 */
const toolState = ref<Tool>('select')

/**
 * 当前工具。默认为「选择」：先框选、再调整、再标注。
 *
 * 用带 setter 的 computed 而不是裸 ref：切换工具的入口有三个
 * （工具栏按钮、快捷键、脚本内部），把「标注工具需要一块画布」
 * 这条规则放进 setter，就不会漏掉任何一个入口。
 */
const tool = computed<Tool>({
  get: () => toolState.value,
  set: (t) => {
    toolState.value = t
    // 「点一下就该有东西」的两个工具（文字、序号）在没有选区时先把整屏选中：
    // 否则这一下点击会被当成「重新框选」，表现为「点了没反应」。
    // 形状类工具不做这一步 —— 它们的第一下本来就是框选，抢掉会打断习惯。
    if ((t === 'text' || t === 'number') && !selection.value) selectAll()
  }
})
/** 画笔颜色与粗细（默认色对齐 B4 色板首色 #EF4444）。 */
const color = ref('#EF4444')
const strokeWidth = ref(3)

/** 已完成的标注（撤销栈）。 */
const annotations = ref<Annotation[]>([])
/** 被撤销掉的标注（重做栈）。撤销之后又画了新东西就清空。 */
const redoStack = ref<Annotation[]>([])
/** 正在画、还没松手的那个标注。 */
const draft = ref<Annotation | null>(null)

/** 文字输入框的位置与内容。 */
const textBox = ref<{ x: number; y: number } | null>(null)
const textValue = ref('')
const textInputRef = ref<HTMLTextAreaElement | null>(null)

/**
 * 输入框的字体与排版参数。
 *
 * 必须与画布上落字用的字体一致（600 字重、20 DIP、行高 1.35 倍）：
 * 输入时看到的框有多大，贴到图上就有多大 —— 否则用户会看到「输入时一行，
 * 落下去变两行」。
 */
const TEXT_FONT_SIZE = 20
const TEXT_FONT = `600 ${TEXT_FONT_SIZE}px "Plus Jakarta Sans", system-ui, sans-serif`
/** 行高倍数：输入框（DIP）和画布上落字（物理像素）都用它，两边不会走偏。 */
const TEXT_LINE_RATIO = 1.35
const TEXT_LINE_H = Math.round(TEXT_FONT_SIZE * TEXT_LINE_RATIO)
/** 与 .text-input 的 padding 保持一致（4px 8px）。 */
const TEXT_PAD_X = 8
const TEXT_PAD_Y = 4
const TEXT_BORDER = 1
/** 空输入时的最小宽度：按占位符量出来，提示语不会被裁掉。 */
const TEXT_PLACEHOLDER = '输入文字（Ctrl+Enter 完成）'
/** 输入框当前尺寸（DIP），随内容实时算。 */
const textBoxSize = ref({ w: 0, h: 0 })

/** 量文字宽度用的离屏 context（只创建一次，字体设置一次）。 */
let measureCtx: CanvasRenderingContext2D | null = null
function textWidth(s: string): number {
  if (!measureCtx) {
    measureCtx = document.createElement('canvas').getContext('2d')
    if (measureCtx) measureCtx.font = TEXT_FONT
  }
  return measureCtx ? measureCtx.measureText(s).width : s.length * TEXT_FONT_SIZE * 0.6
}

/** 放大镜的位置（DIP）与取到的色值。 */
const mag = ref<{ x: number; y: number } | null>(null)
const magHex = ref('')
const magCoord = ref('')
/** 指针是否落在选区内（决定光标形状）。 */
const hoverIn = ref(false)
/** 悬停窗口候选（快速选窗预览）。 */
const hoverWindow = ref<Rect | null>(null)

/** 窗口尺寸（工具栏贴着选区摆放时要靠它判断上下有没有空间）。 */
const viewW = ref(window.innerWidth)
const viewH = ref(window.innerHeight)

/** 出错时的提示（覆盖在画面中间）。 */
const fatal = ref('')
/** 短暂的轻提示（「已保存」这类，不打断操作）。 */
const toast = ref('')
let toastTimer = 0

/** 滚动长截图：Linux 降级隐藏入口。 */
const scrollSupported =
  typeof navigator !== 'undefined' && !/linux/i.test(navigator.userAgent || navigator.platform || '')
/** 是否正处于滚动模式（覆盖层鼠标穿透，靠键盘结束）。 */
const scrolling = ref(false)
let scrollErrStreak = 0
let hoverFetchAt = 0
const HOVER_FETCH_MS = 90
let lastWheelTickAt = 0
const WHEEL_TICK_GAP_MS = 120

function notify(msg: string): void {
  toast.value = msg
  window.clearTimeout(toastTimer)
  toastTimer = window.setTimeout(() => {
    toast.value = ''
  }, 1800)
}

/** 是否已经把键盘焦点抢到本窗口（多屏时需要）。 */
let focused = false

/** 可选的标注颜色（B4 四色板：红 / 橙黄 / 品牌绿 / 蓝）。 */
const COLORS = ['#EF4444', '#F59E0A', '#16A34A', '#2563EB']

/** B4 工具栏的 12 枚工具按钮（顺序与图标严格按原稿）。 */
const TOOL_BUTTONS: Array<{ t: Tool; icon: string; title: string }> = [
  { t: 'select', icon: 'cursor', title: '选择 / 调整选区 (V)' },
  { t: 'rect', icon: 'square', title: '矩形 (R)' },
  { t: 'ellipse', icon: 'ellipse', title: '椭圆 (E)' },
  { t: 'arrow', icon: 'arrowUpRight', title: '箭头 (A)' },
  { t: 'line', icon: 'line', title: '直线 (L)' },
  { t: 'pen', icon: 'edit', title: '画笔 (P)' },
  { t: 'highlight', icon: 'highlight', title: '荧光笔 (H)' },
  { t: 'text', icon: 'text', title: '文字 (T)' },
  { t: 'number', icon: 'number', title: '序号标记 (N)' },
  { t: 'mosaic', icon: 'grid', title: '马赛克 (M)' },
  { t: 'blur', icon: 'blur', title: '模糊 (B)' },
  { t: 'picker', icon: 'eyedropper', title: '取色 (I)' }
]

// ---------------------------------------------------------------------------
// 模板用的派生值
// ---------------------------------------------------------------------------

/**
 * 画布 CSS 尺寸 = 物理像素 / scale（DIP）。
 * 滚动长图可能高于窗口，靠 overlay overflow 滚动；toPhys 用 getBoundingClientRect 仍正确。
 */
const layerSizeStyle = computed(() => {
  const k = scale.value || 1
  return {
    width: `${physW.value / k}px`,
    height: `${physH.value / k}px`,
    inset: 'auto',
    left: '0',
    top: '0'
  }
})

/** 选区边框的样式（DOM 用 DIP，画布用物理像素 —— 这里做一次换算）。 */
const selBoxStyle = computed(() => {
  const s = selection.value ?? hoverWindow.value
  if (!s) return {}
  const k = scale.value
  return {
    left: `${s.x / k}px`,
    top: `${s.y / k}px`,
    width: `${s.w / k}px`,
    height: `${s.h / k}px`
  }
})

/** 选区尺寸标签（给用户看截到多大，单位是物理像素 = 输出图的真实像素；B4 带 px 后缀）。 */
const selSizeText = computed(() => {
  const s = selection.value ?? hoverWindow.value
  if (!s) return ''
  return `${Math.round(s.w)} × ${Math.round(s.h)} px`
})

/** 选区贴顶时，尺寸标签收进选区内部左上角，避免被屏幕边缘裁掉。 */
const tagInside = computed(() => {
  const s = selection.value ?? hoverWindow.value
  if (!s) return false
  return s.y / (scale.value || 1) < 44
})

/**
 * 文字输入框的位置与尺寸。
 *
 * 尺寸不写死：输入框跟着文字长（宽按最长的一行，高按行数），见 fitTextBox。
 * 位置在这里贴边回收：输入框如果落在窗口外，用户看到的只是「点了没反应」。
 */
const textBoxStyle = computed(() => {
  const t = textBox.value
  if (!t) return {}
  const k = scale.value
  const { w, h } = textBoxSize.value
  const x = Math.min(t.x / k, Math.max(0, viewW.value - w))
  const y = Math.min(t.y / k, Math.max(0, viewH.value - h))
  // line-height 跟着常量走，避免 CSS 与画布行高各写一份、日后走偏。
  return { left: `${x}px`, top: `${y}px`, width: `${w}px`, height: `${h}px`, lineHeight: `${TEXT_LINE_H}px` }
})

/**
 * 按当前内容重算输入框尺寸。
 *
 * 宽 = 最长一行（折行由 Enter 决定，不自动换行）；高 = 行数 × 行高。
 * 上限贴着窗口：一行极长的文字不该把框顶出屏幕。
 */
function fitTextBox(): void {
  const lines = textValue.value.split('\n')
  const longest = Math.max(textWidth(TEXT_PLACEHOLDER), ...lines.map((l) => textWidth(l)))
  const maxW = Math.max(160, viewW.value - 16)
  const maxH = Math.max(TEXT_LINE_H + 2 * (TEXT_PAD_Y + TEXT_BORDER), viewH.value - 16)
  // +2：量出来的字宽与浏览器实际排版差不到 1px，但差一点就会让输入框
  // 冒出横向滚动条 —— 留一点余量比事后调参便宜。
  const w = Math.min(maxW, Math.ceil(longest) + 2 * (TEXT_PAD_X + TEXT_BORDER) + 2)
  const h = Math.min(maxH, lines.length * TEXT_LINE_H + 2 * (TEXT_PAD_Y + TEXT_BORDER))
  textBoxSize.value = { w, h }
}

/** 八个控制点的位置（DIP）。 */
const handles = computed(() => {
  const s = selection.value
  if (!s) return []
  const k = scale.value
  const x = s.x / k
  const y = s.y / k
  const w = s.w / k
  const h = s.h / k
  const list: Array<[Handle, number, number]> = [
    ['nw', x, y],
    ['n', x + w / 2, y],
    ['ne', x + w, y],
    ['e', x + w, y + h / 2],
    ['se', x + w, y + h],
    ['s', x + w / 2, y + h],
    ['sw', x, y + h],
    ['w', x, y + h / 2]
  ]
  return list.map(([k2, cx, cy]) => ({
    key: k2,
    style: { left: `${cx}px`, top: `${cy}px` }
  }))
})

/**
 * 工具栏位置：贴着选区下沿；下面放不下就翻到上沿。
 *
 * 固定贴在屏幕底部是最省事的，但选区常在屏幕下半部分 ——
 * 那时工具栏会盖住正要标注的内容。
 */
const barStyle = computed<Record<string, string | undefined>>(() => {
  const s = selection.value
  if (!s) return {}
  const k = scale.value
  const BAR = 58
  const GAP = 24
  const cx = (s.x + s.w / 2) / k
  const below = (s.y + s.h) / k + GAP
  const above = s.y / k - GAP - BAR
  // 翻到顶部时让开 20px 处的 KeyHintPill（高 34，底部到 54），工具栏从 64px 起放。
  const top = below + BAR <= viewH.value - 8 ? below : Math.max(64, above)
  // B4 工具条宽约 980px；用实际可用半宽夹紧，避免窄窗口下工具条跑出屏幕。
  const half = Math.min(490, Math.max(120, (viewW.value - 16) / 2))
  const left = Math.min(Math.max(cx, half), Math.max(half, viewW.value - half))
  return { left: `${left}px`, top: `${top}px`, bottom: 'auto' }
})

/**
 * 放大镜的位置样式。
 *
 * 用 v-show + 这段样式，而不是 v-if：放大镜一出现就要立刻往上画像素，
 * v-if 插入的 DOM 在本次事件里还没挂载，第一次移动会画出空白。
 */
const magStyle = computed<Record<string, string | undefined>>(() =>
  mag.value ? { left: `${mag.value.x}px`, top: `${mag.value.y}px` } : { display: 'none' }
)

/** 画布光标：选择工具且指针在选区内 → 移动；其余 → 十字。 */
const canvasCursor = computed(() => {
  if (drag.value?.kind === 'move') return 'move'
  if (drag.value) return 'crosshair'
  if (tool.value === 'select' && hoverIn.value) return 'move'
  return 'crosshair'
})

// ---------------------------------------------------------------------------
// 画布准备
// ---------------------------------------------------------------------------

function ctx2d(c: HTMLCanvasElement | null): CanvasRenderingContext2D | null {
  return c ? c.getContext('2d') : null
}

function normalizeRect(r: Rect): Rect {
  return {
    x: r.w < 0 ? r.x + r.w : r.x,
    y: r.h < 0 ? r.y + r.h : r.y,
    w: Math.abs(r.w),
    h: Math.abs(r.h)
  }
}

/**
 * 画底图并铺好遮罩。
 *
 * 遮罩的做法：先铺一层半透明黑，再用四个矩形把选区【留亮】。
 *
 * 为什么不直接铺黑再挖洞：挖洞（destination-out）会把底图一起挖穿，
 * 选区里露出的是窗口的透明背景 —— 也就是【实时桌面】，
 * 而不是抓屏那一刻的画面。用户正在拖动选区时，底下的内容可能已经变了
 * （比如鼠标悬停导致的高亮），那就不是他要截的东西了。
 */
function paintBase(): void {
  const canvas = bgRef.value
  const ctx = ctx2d(canvas)
  const img = baseImg.value
  if (!canvas || !ctx || !img) return

  ctx.clearRect(0, 0, physW.value, physH.value)
  ctx.drawImage(img, 0, 0, physW.value, physH.value)

  const sel = selection.value
  if (!sel) {
    // 还没选区：整屏变暗。
    ctx.fillStyle = 'rgba(10, 18, 33, 0.6)'
    ctx.fillRect(0, 0, physW.value, physH.value)
    return
  }

  // 选区外变暗（B4 Dim 层 #0A1221 @ 60%，四个矩形围出选区）。
  ctx.fillStyle = 'rgba(10, 18, 33, 0.6)'
  const { x, y, w, h } = sel
  ctx.fillRect(0, 0, physW.value, y)
  ctx.fillRect(0, y + h, physW.value, physH.value - (y + h))
  ctx.fillRect(0, y, x, h)
  ctx.fillRect(x + w, y, physW.value - (x + w), h)
}

// ---------------------------------------------------------------------------
// 标注绘制
// ---------------------------------------------------------------------------

/** 画一个箭头（含箭头头部）。 */
function drawArrow(
  ctx: CanvasRenderingContext2D,
  x1: number,
  y1: number,
  x2: number,
  y2: number,
  color: string,
  width: number
): void {
  const angle = Math.atan2(y2 - y1, x2 - x1)
  const head = Math.max(12, width * 4)
  ctx.strokeStyle = color
  ctx.fillStyle = color
  ctx.lineWidth = width
  ctx.lineCap = 'round'
  ctx.beginPath()
  ctx.moveTo(x1, y1)
  ctx.lineTo(x2, y2)
  ctx.stroke()

  ctx.beginPath()
  ctx.moveTo(x2, y2)
  ctx.lineTo(x2 - head * Math.cos(angle - Math.PI / 7), y2 - head * Math.sin(angle - Math.PI / 7))
  ctx.lineTo(x2 - head * Math.cos(angle + Math.PI / 7), y2 - head * Math.sin(angle + Math.PI / 7))
  ctx.closePath()
  ctx.fill()
}

/** 折线（画笔 / 荧光笔共用一个描边过程）。 */
function strokePolyline(ctx: CanvasRenderingContext2D, points: Pt[]): void {
  if (points.length < 2) return
  ctx.beginPath()
  ctx.moveTo(points[0].x, points[0].y)
  for (const p of points) ctx.lineTo(p.x, p.y)
  ctx.stroke()
}

/**
 * 画马赛克。
 *
 * 做法是「把那一小块缩小再放大」：缩小丢掉细节，放大时关掉插值
 * 就成了马赛克。像素块的大小随选区大小走（固定 8 倍缩小在很小的
 * 选区上会糊成一片，在很大的选区上又不够花）。
 *
 * 取样源是 clean 而不是 bgRef：bgRef 上有遮罩层，若马赛克矩形有一半
 * 落在选区外，取样就会把「压暗后的像素」也一起放进来。
 */
function drawMosaic(ctx: CanvasRenderingContext2D, a: Extract<Annotation, { kind: 'mosaic' }>): void {
  const src = clean.value ?? bgRef.value
  if (!src) return
  const r = normalizeRect(a)
  const w = Math.max(1, r.w)
  const h = Math.max(1, r.h)
  const block = Math.max(4, Math.round(Math.max(w, h) / 24))
  const cols = Math.max(1, Math.ceil(w / block))
  const rows = Math.max(1, Math.ceil(h / block))

  const tmp = document.createElement('canvas')
  tmp.width = cols
  tmp.height = rows
  const tctx = tmp.getContext('2d')
  if (!tctx) return
  tctx.drawImage(src, r.x, r.y, w, h, 0, 0, cols, rows)

  ctx.save()
  ctx.imageSmoothingEnabled = false
  ctx.drawImage(tmp, 0, 0, cols, rows, r.x, r.y, w, h)
  ctx.restore()
}

/**
 * 模糊：先缩到很小再平滑放大（与马赛克同路径，开启插值即成柔和模糊）。
 * 取样同样走 clean，避免选区外遮罩渗入。
 */
function drawBlur(ctx: CanvasRenderingContext2D, a: Extract<Annotation, { kind: 'blur' }>): void {
  const src = clean.value ?? bgRef.value
  if (!src) return
  const r = normalizeRect(a)
  const w = Math.max(1, r.w)
  const h = Math.max(1, r.h)
  const factor = 12
  const sw = Math.max(1, Math.round(w / factor))
  const sh = Math.max(1, Math.round(h / factor))

  const tmp = document.createElement('canvas')
  tmp.width = sw
  tmp.height = sh
  const tctx = tmp.getContext('2d')
  if (!tctx) return
  tctx.imageSmoothingEnabled = true
  tctx.imageSmoothingQuality = 'high'
  tctx.drawImage(src, r.x, r.y, w, h, 0, 0, sw, sh)

  ctx.save()
  ctx.imageSmoothingEnabled = true
  ctx.imageSmoothingQuality = 'high'
  ctx.drawImage(tmp, 0, 0, sw, sh, r.x, r.y, w, h)
  ctx.restore()
}

/** 颜色是否偏亮（亮底上的数字要用深色，否则白字白底看不见）。 */
function isLight(hex: string): boolean {
  const m = /^#([0-9a-f]{6})$/i.exec(hex)
  if (!m) return false
  const n = parseInt(m[1], 16)
  const r = (n >> 16) & 255
  const g = (n >> 8) & 255
  const b = n & 255
  return (r * 299 + g * 587 + b * 114) / 1000 > 160
}

/** 画序号气泡（① 这类标记，用圆圈 + 数字，不依赖字体里的带圈字符）。 */
function drawBadge(
  ctx: CanvasRenderingContext2D,
  x: number,
  y: number,
  n: number,
  bg: string
): void {
  const r = 15
  ctx.beginPath()
  ctx.arc(x, y, r, 0, Math.PI * 2)
  ctx.fillStyle = bg
  ctx.fill()
  ctx.fillStyle = isLight(bg) ? '#111' : '#fff'
  ctx.font = '700 18px "Plus Jakarta Sans", system-ui, sans-serif'
  ctx.textAlign = 'center'
  ctx.textBaseline = 'middle'
  ctx.fillText(String(n), x, y + 1)
  // 复位：textAlign 是全局状态，不复位会让后面的文字标注偏移。
  ctx.textAlign = 'start'
  ctx.textBaseline = 'alphabetic'
}

/** 画一个标注。 */
function drawAnnotation(ctx: CanvasRenderingContext2D, a: Annotation): void {
  switch (a.kind) {
    case 'rect': {
      const r = normalizeRect(a)
      ctx.strokeStyle = a.color
      ctx.lineWidth = a.width
      ctx.lineJoin = 'round'
      ctx.strokeRect(r.x, r.y, r.w, r.h)
      break
    }
    case 'ellipse': {
      const r = normalizeRect(a)
      if (r.w < 1 || r.h < 1) return
      ctx.strokeStyle = a.color
      ctx.lineWidth = a.width
      ctx.beginPath()
      ctx.ellipse(r.x + r.w / 2, r.y + r.h / 2, r.w / 2, r.h / 2, 0, 0, Math.PI * 2)
      ctx.stroke()
      break
    }
    case 'arrow':
      drawArrow(ctx, a.x1, a.y1, a.x2, a.y2, a.color, a.width)
      break
    case 'line':
      ctx.strokeStyle = a.color
      ctx.lineWidth = a.width
      ctx.lineCap = 'round'
      ctx.beginPath()
      ctx.moveTo(a.x1, a.y1)
      ctx.lineTo(a.x2, a.y2)
      ctx.stroke()
      break
    case 'pen':
      ctx.strokeStyle = a.color
      ctx.lineWidth = a.width
      ctx.lineCap = 'round'
      ctx.lineJoin = 'round'
      strokePolyline(ctx, a.points)
      break
    case 'highlight':
      // 荧光笔：粗、半透明、圆头。半透明是重点 —— 它要「标出来」而不是
      // 「盖住」，下方的文字必须还能读。
      ctx.save()
      ctx.globalAlpha = 0.32
      ctx.strokeStyle = a.color
      ctx.lineWidth = Math.max(8, a.width * 5)
      ctx.lineCap = 'round'
      ctx.lineJoin = 'round'
      strokePolyline(ctx, a.points)
      ctx.restore()
      break
    case 'text': {
      ctx.fillStyle = a.color
      ctx.font = `600 ${a.size}px "Plus Jakarta Sans", system-ui, sans-serif`
      ctx.textBaseline = 'top'
      // 多行：按输入框里的换行逐行落字，行高用同一个倍数（见 TEXT_LINE_RATIO）
      const lines = a.text.split('\n')
      const lh = a.size * TEXT_LINE_RATIO
      for (let i = 0; i < lines.length; i++) ctx.fillText(lines[i], a.x, a.y + i * lh)
      break
    }
    case 'mosaic':
      drawMosaic(ctx, a)
      break
    case 'blur':
      drawBlur(ctx, a)
      break
    case 'number':
      drawBadge(ctx, a.x, a.y, a.n, a.color)
      break
  }
}

/** 重画整个标注层。 */
function repaintAnnotations(): void {
  const ctx = ctx2d(annoRef.value)
  if (!ctx) return
  ctx.clearRect(0, 0, physW.value, physH.value)
  for (const a of annotations.value) drawAnnotation(ctx, a)
  if (draft.value) drawAnnotation(ctx, draft.value)
}

// ---------------------------------------------------------------------------
// 放大镜与取色
// ---------------------------------------------------------------------------

/** 取向上的颜色（clean 底图，不含遮罩）。 */
function hexAt(p: Pt): string {
  const c = clean.value
  if (!c) return ''
  const ctx = c.getContext('2d', { willReadFrequently: true })
  if (!ctx) return ''
  const x = Math.max(0, Math.min(c.width - 1, Math.floor(p.x)))
  const y = Math.max(0, Math.min(c.height - 1, Math.floor(p.y)))
  const d = ctx.getImageData(x, y, 1, 1).data
  return '#' + [d[0], d[1], d[2]].map((v) => v.toString(16).padStart(2, '0')).join('')
}

/** 把放大镜画出来（B4 8×8 像素格，112×88）：中心那一格就是取到的像素。 */
function drawMag(p: Pt): void {
  const c = magRef.value
  const src = clean.value
  if (!c || !src) return
  const ctx = c.getContext('2d')
  if (!ctx) return
  const SRC_W = 8
  const SRC_H = 8
  ctx.fillStyle = '#f3f6f4'
  ctx.fillRect(0, 0, c.width, c.height)
  ctx.imageSmoothingEnabled = false
  ctx.drawImage(src, Math.floor(p.x) - 4, Math.floor(p.y) - 4, SRC_W, SRC_H, 0, 0, c.width, c.height)
  const cw = c.width / SRC_W
  const ch = c.height / SRC_H
  // B4 PixelGrid 的像素白缝：让每一格边界像棋盘一样清晰可读。
  ctx.strokeStyle = 'rgba(255, 255, 255, 0.75)'
  ctx.lineWidth = 1
  ctx.beginPath()
  for (let i = 1; i < SRC_W; i++) {
    ctx.moveTo(i * cw + 0.5, 0)
    ctx.lineTo(i * cw + 0.5, c.height)
  }
  for (let j = 1; j < SRC_H; j++) {
    ctx.moveTo(0, j * ch + 0.5)
    ctx.lineTo(c.width, j * ch + 0.5)
  }
  ctx.stroke()
  // 中心格（索引 4）外扩一圈深绿 + 白心框，纯色块上也能一眼找到当前像素。
  ctx.strokeStyle = '#15803d'
  ctx.lineWidth = 2
  ctx.strokeRect(4 * cw - 1, 4 * ch - 1, cw + 2, ch + 2)
  ctx.strokeStyle = '#ffffff'
  ctx.lineWidth = 1.5
  ctx.strokeRect(4 * cw + 1.5, 4 * ch + 1.5, cw - 3, ch - 3)
}

/** 隐藏放大镜（指针移出覆盖层时）。 */
function hideMag(): void {
  mag.value = null
  hoverIn.value = false
  hoverWindow.value = null
}

/** 指针一动就更新放大镜位置、坐标与色值。 */
function updateMagnifier(e: PointerEvent, p: Pt): void {
  const MW = 128
  const MH = 134
  const GAP = 20
  let left = e.clientX + GAP
  let top = e.clientY + GAP
  if (left + MW > viewW.value - 8) left = e.clientX - MW - GAP
  if (top + MH > viewH.value - 8) top = e.clientY - MH - GAP
  mag.value = { x: Math.max(8, left), y: Math.max(8, top) }
  magCoord.value = `${Math.round(p.x)},${Math.round(p.y)}`
  magHex.value = hexAt(p).toUpperCase()
  drawMag(p)
}

/**
 * 把文本写进系统剪贴板。失败返回 false（调用方负责提示）。
 *
 * 先走 Wails 的 Clipboard：它直接调平台 API，不像浏览器的
 * navigator.clipboard 那样受「安全上下文 / 文档焦点」约束 ——
 * 覆盖层是个无边框置顶窗口，后者在部分环境下会被拒。
 */
async function copyText(text: string): Promise<boolean> {
  try {
    await Clipboard.SetText(text)
    return true
  } catch {
    // 降级预览（非 Wails 环境）会走到下面两条路。
  }
  try {
    await navigator.clipboard.writeText(text)
    return true
  } catch {
    // WebView 未授予剪贴板权限时退回 execCommand：
    // 覆盖层窗口此刻有焦点，这条路通常能成。
  }
  try {
    const el = document.createElement('textarea')
    el.value = text
    el.style.position = 'fixed'
    el.style.left = '-9999px'
    el.style.opacity = '0'
    document.body.appendChild(el)
    el.select()
    const ok = document.execCommand('copy')
    el.remove()
    return ok
  } catch {
    return false
  }
}

/**
 * 吸管：取色并【复制到剪贴板】。
 *
 * 取色的用途几乎都是「把这个色值拿到别处去用」（写 CSS、填设计稿），
 * 所以主动作是复制；顺带把它设为当前标注色，方便接着画。
 * 工具不切走：连点几个色块是常见用法。
 */
async function pickColor(p: Pt): Promise<void> {
  const hex = hexAt(p)
  if (!hex) {
    notify('这一处取不到颜色')
    return
  }
  color.value = hex
  const ok = await copyText(hex)
  notify(ok ? `已复制颜色 ${hex}` : `色值 ${hex}（复制失败）`)
}

// ---------------------------------------------------------------------------
// 鼠标交互
// ---------------------------------------------------------------------------

/** 屏幕坐标 → 画布的物理像素坐标。 */
function toPhys(e: PointerEvent): Pt {
  const canvas = annoRef.value
  if (!canvas) return { x: 0, y: 0 }
  const rect = canvas.getBoundingClientRect()
  return {
    x: (e.clientX - rect.left) * scale.value,
    y: (e.clientY - rect.top) * scale.value
  }
}

/** 限制在画布范围内。 */
function clamp(p: Pt): Pt {
  return {
    x: Math.max(0, Math.min(physW.value, p.x)),
    y: Math.max(0, Math.min(physH.value, p.y))
  }
}

/** 点是否落在已有选区里。 */
function inSelection(p: Pt): boolean {
  const s = selection.value
  if (!s) return false
  return p.x >= s.x && p.x <= s.x + s.w && p.y >= s.y && p.y <= s.y + s.h
}

/**
 * 第一次动手时把键盘焦点抢回本块屏。
 *
 * 多屏时焦点可能在别的屏上，不抢回来的话 Esc / Enter 会被送到那边去
 * （表现为「按了没反应」）。
 */
function stealFocus(): void {
  if (focused) return
  focused = true
  void getApi()
    .then((api) => api.focusOverlay(displayIndex))
    .catch(() => {
      /* 抢焦点失败不影响鼠标操作 */
    })
}

function startSelection(p: Pt): void {
  hoverWindow.value = null
  selection.value = { x: p.x, y: p.y, w: 0, h: 0 }
  drag.value = { kind: 'select', start: p }
  paintBase()
}

async function updateHoverWindow(p: Pt): Promise<void> {
  if (scrolling.value || tool.value !== 'select' || drag.value || selection.value) return
  const now = Date.now()
  if (now - hoverFetchAt < HOVER_FETCH_MS) return
  hoverFetchAt = now
  try {
    const api = await getApi()
    const hit = await api.hoverWindow(displayIndex, Math.round(p.x), Math.round(p.y))
    if (!hit.found || hit.w < 1 || hit.h < 1) {
      hoverWindow.value = null
      return
    }
    hoverWindow.value = { x: hit.x, y: hit.y, w: hit.w, h: hit.h }
  } catch {
    hoverWindow.value = null
  }
}

function onDown(e: PointerEvent): void {
  // 正在输入文字时：点别处等于「确认这段文字」，这一下点击不再做别的事。
  if (textBox.value) {
    commitText()
    return
  }
  annoRef.value?.setPointerCapture(e.pointerId)
  stealFocus()
  const p = clamp(toPhys(e))

  if (tool.value === 'picker') {
    void pickColor(p)
    return
  }

  if (tool.value === 'select') {
    // 快速选窗：悬停高亮后单击即锁定，不必再拖框。
    if (!selection.value && hoverWindow.value) {
      selection.value = { ...hoverWindow.value }
      hoverWindow.value = null
      paintBase()
      return
    }
    // 在选区内按下 = 整体平移；在外按下 = 重新框选。
    if (selection.value && inSelection(p)) {
      drag.value = { kind: 'move', start: p, origin: { ...selection.value } }
      return
    }
    startSelection(p)
    return
  }

  // 标注工具：落点在选区内才画，否则当作重新框选。
  if (selection.value && inSelection(p)) {
    beginAnnotation(p)
    return
  }
  startSelection(p)
}

/** 按拖拽状态机更新选区。 */
function applyDrag(p: Pt): void {
  const d = drag.value
  if (!d) return
  if (d.kind === 'select') {
    selection.value = normalizeRect({ x: d.start.x, y: d.start.y, w: p.x - d.start.x, h: p.y - d.start.y })
  } else if (d.kind === 'move') {
    const o = d.origin
    const x = Math.max(0, Math.min(physW.value - o.w, o.x + (p.x - d.start.x)))
    const y = Math.max(0, Math.min(physH.value - o.h, o.y + (p.y - d.start.y)))
    selection.value = { x, y, w: o.w, h: o.h }
  } else {
    selection.value = resizeRect(d.origin, d.handle, p.x - d.start.x, p.y - d.start.y)
  }
  paintBase()
}

/**
 * 控制点缩放。
 *
 * 四条边各自独立：往左拖「西」边时，x 变、w 反向变，右下角不动 ——
 * 这是用户对「拖动一个角」的预期。最小保留 4 个物理像素，
 * 否则可以把选区拖没，之后既看不见也没法再抓住它。
 */
function resizeRect(o: Rect, h: Handle, dx: number, dy: number): Rect {
  let x = o.x
  let y = o.y
  let w = o.w
  let hh = o.h
  if (h.includes('w')) {
    const nx = Math.max(0, Math.min(o.x + o.w - 4, o.x + dx))
    x = nx
    w = o.x + o.w - nx
  }
  if (h.includes('e')) w = Math.max(4, Math.min(physW.value - o.x, o.w + dx))
  if (h.includes('n')) {
    const ny = Math.max(0, Math.min(o.y + o.h - 4, o.y + dy))
    y = ny
    hh = o.y + o.h - ny
  }
  if (h.includes('s')) hh = Math.max(4, Math.min(physH.value - o.y, o.h + dy))
  return { x, y, w, h: hh }
}

function onMove(e: PointerEvent): void {
  const p = clamp(toPhys(e))
  updateMagnifier(e, p)
  if (drag.value) {
    applyDrag(p)
    return
  }
  void updateHoverWindow(p)
  hoverIn.value = tool.value === 'select' && inSelection(p)
  if (draft.value) {
    updateDraft(p)
    repaintAnnotations()
  }
}

function onUp(): void {
  const d = drag.value
  drag.value = null
  if (d && d.kind === 'select') {
    const s = selection.value
    // 极小的框按误触处理：直接丢掉。
    if (!s || s.w < 4 || s.h < 4) selection.value = null
    paintBase()
    return
  }
  if (draft.value) finishAnnotation()
}

function onHandleDown(e: PointerEvent, h: Handle): void {
  if (textBox.value) return
  e.preventDefault()
  e.stopPropagation()
  ;(e.currentTarget as HTMLElement).setPointerCapture(e.pointerId)
  const s = selection.value
  if (!s) return
  stealFocus()
  drag.value = { kind: 'resize', handle: h, start: clamp(toPhys(e)), origin: { ...s } }
}

function onHandleMove(e: PointerEvent): void {
  const p = clamp(toPhys(e))
  updateMagnifier(e, p)
  applyDrag(p)
}

function onHandleUp(): void {
  drag.value = null
}

/** 双击选区内部 = 完成（与微信/QQ 的习惯一致）。 */
function onDoubleClick(e: MouseEvent): void {
  if (textBox.value) return
  if (tool.value !== 'select') return
  const canvas = annoRef.value
  if (!canvas) return
  const rect = canvas.getBoundingClientRect()
  const p = clamp({
    x: (e.clientX - rect.left) * scale.value,
    y: (e.clientY - rect.top) * scale.value
  })
  if (inSelection(p)) void finish()
}

// ---------------------------------------------------------------------------
// 标注的开始 / 更新 / 收尾
// ---------------------------------------------------------------------------

/** 下一个序号（按现有序号标注计数，撤销后自动回退）。 */
function nextNumber(): number {
  return annotations.value.filter((a) => a.kind === 'number').length + 1
}

function beginAnnotation(p: Pt): void {
  const base: Stroke = { color: color.value, width: strokeWidth.value }
  switch (tool.value) {
    case 'rect':
      draft.value = { kind: 'rect', x: p.x, y: p.y, w: 0, h: 0, ...base }
      break
    case 'ellipse':
      draft.value = { kind: 'ellipse', x: p.x, y: p.y, w: 0, h: 0, ...base }
      break
    case 'mosaic':
      draft.value = { kind: 'mosaic', x: p.x, y: p.y, w: 0, h: 0 }
      break
    case 'blur':
      draft.value = { kind: 'blur', x: p.x, y: p.y, w: 0, h: 0 }
      break
    case 'arrow':
      draft.value = { kind: 'arrow', x1: p.x, y1: p.y, x2: p.x, y2: p.y, ...base }
      break
    case 'line':
      draft.value = { kind: 'line', x1: p.x, y1: p.y, x2: p.x, y2: p.y, ...base }
      break
    case 'pen':
      draft.value = { kind: 'pen', points: [p], ...base }
      break
    case 'highlight':
      draft.value = { kind: 'highlight', points: [p], ...base }
      break
    case 'text':
      openTextBox(p)
      break
    case 'number':
      // 序号没有「拖」的过程：按一下就该落一个气泡。
      annotations.value.push({
        kind: 'number',
        x: p.x,
        y: p.y,
        n: nextNumber(),
        color: color.value
      })
      redoStack.value = []
      repaintAnnotations()
      break
    case 'select':
    case 'picker':
      break
  }
}

function updateDraft(p: Pt): void {
  const d = draft.value
  if (!d) return
  if (d.kind === 'rect' || d.kind === 'mosaic' || d.kind === 'blur' || d.kind === 'ellipse') {
    d.w = p.x - d.x
    d.h = p.y - d.y
  } else if (d.kind === 'arrow' || d.kind === 'line') {
    d.x2 = p.x
    d.y2 = p.y
  } else if (d.kind === 'pen' || d.kind === 'highlight') {
    d.points.push(p)
  }
}

function finishAnnotation(): void {
  const d = draft.value
  draft.value = null
  if (!d) return
  // 忽略误触（点一下就松手）。
  if (d.kind === 'rect' || d.kind === 'mosaic' || d.kind === 'blur' || d.kind === 'ellipse') {
    if (Math.abs(d.w) < 4 || Math.abs(d.h) < 4) return
    // 反向拖出来的框统一成左上角 + 正的宽高：合成时按矩形裁切，
    // 留着负宽高会在下游多一次「这里会不会是反的」的猜。
    const r = normalizeRect(d)
    d.x = r.x
    d.y = r.y
    d.w = r.w
    d.h = r.h
  } else if (d.kind === 'arrow' || d.kind === 'line') {
    if (Math.hypot(d.x2 - d.x1, d.y2 - d.y1) < 6) return
  } else if (d.kind === 'pen' || d.kind === 'highlight') {
    if (d.points.length < 2) return
  }
  annotations.value.push(d)
  redoStack.value = []
  repaintAnnotations()
}

// ---------------------------------------------------------------------------
// 文字
// ---------------------------------------------------------------------------

/**
 * 在点击处打开文字输入框。
 *
 * 焦点要抢两次：nextTick 负责「元素刚挂载」，setTimeout 负责「窗口焦点
 * 刚被 RPC 抢回来」—— 多屏时 focusOverlay 是异步的，它晚于微任务落地，
 * 会把刚拿到焦点的输入框再抢走，表现就是「点了有框、但打字没反应」。
 */
function openTextBox(p: Pt): void {
  textBox.value = { x: p.x, y: p.y }
  textValue.value = ''
  // 尺寸要按空内容算一次：不先算的话，第一帧会用上一段文字的尺寸闪一下。
  fitTextBox()
  // 放大镜是「指针附近的浮层」，它盖住输入框就谁也打不了字。
  mag.value = null
  nextTick(() => {
    textInputRef.value?.focus({ preventScroll: true })
    window.setTimeout(() => textInputRef.value?.focus({ preventScroll: true }), 60)
  })
}

/** 敲字就重算尺寸：输入框跟着文字长，而不是固定宽度里横向滚动。 */
watch(textValue, fitTextBox)
watch(tool, (t) => {
  if (t !== 'select') hoverWindow.value = null
})

function commitText(): void {
  const box = textBox.value
  const text = textValue.value.trim()
  textBox.value = null
  if (!box || !text) return
  annotations.value.push({
    kind: 'text',
    x: box.x,
    y: box.y,
    text,
    color: color.value,
    // 字号按 DIP 定，落到物理像素上乘以缩放比。
    size: Math.max(16, Math.round(20 * scale.value))
  })
  redoStack.value = []
  repaintAnnotations()
}

function cancelText(): void {
  textBox.value = null
  textValue.value = ''
}

/**
 * 输入框里的按键处理。
 *
 * 现在支持多行：回车就是换行（不再提交）；提交走 Ctrl/Cmd+Enter，
 * 或者鼠标点到别处（onDown 里会 commitText）。
 *
 * 必须先看 isComposing：中文输入法选词时按回车是「确认候选词」，
 * 不是「确认这段文字」。不判这一下，打一半的拼音会被直接提交。
 */
function onTextKey(e: KeyboardEvent): void {
  if (e.isComposing || e.keyCode === 229) return
  if (e.key === 'Enter' && (e.ctrlKey || e.metaKey)) {
    e.preventDefault()
    e.stopPropagation()
    commitText()
  }
}

/** 输入框里的 Esc：输入法正在组词时，这一次 Esc 归输入法。 */
function onTextEsc(e: KeyboardEvent): void {
  if (e.isComposing || e.keyCode === 229) return
  e.preventDefault()
  e.stopPropagation()
  cancelText()
}

// ---------------------------------------------------------------------------
// 工具栏动作
// ---------------------------------------------------------------------------

function undo(): void {
  const last = annotations.value.pop()
  if (!last) return
  redoStack.value.push(last)
  repaintAnnotations()
}

function redo(): void {
  const a = redoStack.value.pop()
  if (!a) return
  annotations.value.push(a)
  repaintAnnotations()
}

function selectAll(): void {
  selection.value = { x: 0, y: 0, w: physW.value, h: physH.value }
  paintBase()
}

function clearSelection(): void {
  selection.value = null
  hoverWindow.value = null
  paintBase()
}

async function cancel(): Promise<void> {
  stopScrollLoop()
  try {
    const api = await getApi()
    await api.cancelOverlay()
  } catch {
    // 后端已经把窗口关了；这里失败无所谓。
  }
}

function stopScrollLoop(): void {
  scrolling.value = false
  scrollErrStreak = 0
  lastWheelTickAt = 0
}

/** 把 OverlayImage 应用到画布（初次加载与滚动结束后共用）。 */
async function applyOverlayImage(img: {
  mime: string
  width: number
  height: number
  scaleFactor: number
  dataBase64: string
}): Promise<void> {
  scale.value = img.scaleFactor || 1
  physW.value = img.width
  physH.value = img.height

  const el = new Image()
  await new Promise<void>((resolve, reject) => {
    el.onload = () => resolve()
    el.onerror = () => reject(new Error('底图解码失败'))
    el.src = `data:${img.mime};base64,${img.dataBase64}`
  })
  baseImg.value = el

  for (const c of [bgRef.value, annoRef.value]) {
    if (!c) continue
    c.width = physW.value
    c.height = physH.value
  }
  buildClean(el)
  annotations.value = []
  redoStack.value = []
  draft.value = null
  selection.value = { x: 0, y: 0, w: physW.value, h: physH.value }
  paintBase()
  repaintAnnotations()
}

async function startScroll(): Promise<void> {
  const sel = selection.value
  if (!sel || !scrollSupported || scrolling.value) return
  if (sel.w < 4 || sel.h < 4) {
    notify('请先框选可滚动区域')
    return
  }
  try {
    const api = await getApi()
    await api.beginScroll(displayIndex, sel.x, sel.y, sel.w, sel.h)
  } catch (e: any) {
    notify(String(e?.message ?? e) || '无法开始滚动截图')
    return
  }
  scrolling.value = true
  scrollErrStreak = 0
  hoverWindow.value = null
  notify('滚动模式：在选区滚轮 · Enter 完成 · Esc 取消')
}

function onWheel(e: WheelEvent): void {
  if (!scrolling.value) return
  // 滚动模式下滚轮给下层窗口，同时我们只在滚轮发生时抓一帧。
  e.preventDefault()
  const now = Date.now()
  if (now - lastWheelTickAt < WHEEL_TICK_GAP_MS) return
  lastWheelTickAt = now
  void tickScroll()
}

async function tickScroll(): Promise<void> {
  if (!scrolling.value) return
  try {
    const api = await getApi()
    const prev = await api.scrollTick()
    if (prev.status === 'unchanged') {
      notify(`没有新内容（${prev.width}×${prev.height}）`)
    } else {
      notify(`长图 ${prev.width}×${prev.height}`)
    }
    scrollErrStreak = 0
  } catch (e: any) {
    scrollErrStreak++
    notify(
      scrollErrStreak >= 3
        ? `滚动抓帧失败，已退出：${String(e?.message ?? e) || '未知错误'}`
        : `滚动抓帧失败（重试 ${scrollErrStreak}/3）：${String(e?.message ?? e) || '未知错误'}`
    )
    if (scrollErrStreak >= 3) await cancelScrollMode()
  }
}

async function finishScroll(): Promise<void> {
  if (!scrolling.value) return
  stopScrollLoop()
  try {
    const api = await getApi()
    const img = await api.endScroll()
    await applyOverlayImage(img)
    notify('滚动完成，可继续标注')
  } catch (e: any) {
    scrolling.value = false
    notify(String(e?.message ?? e) || '结束滚动失败')
  }
}

async function cancelScrollMode(): Promise<void> {
  stopScrollLoop()
  try {
    const api = await getApi()
    await api.cancelScroll()
  } catch {
    // 忽略
  }
  notify('已取消滚动')
}

/**
 * 导出并压缩到能发出去的大小。
 *
 * 为什么要压：接收侧对单条图片消息有 512KB 上限（协议面的约束），
 * 而 4K 屏上随手框一块就可能编出 1MB 以上的 JPEG。做法是逐档降质量，
 * 都不够再按比例缩小 —— 宁可稍微糊一点，也不要让用户点了「完成」之后
 * 收到一句「图片过大」。
 *
 * 底图与标注层各取选区那一块贴到新画布上 —— 选区外的部分（变暗的）
 * 自然被裁掉。
 */
function composeFitted(sel: Rect): { data: string; width: number; height: number } | null {
  const bg = bgRef.value
  const anno = annoRef.value
  if (!bg || !anno) return null

  const limit = 460 * 1024
  const qualities = [0.92, 0.85, 0.75, 0.65, 0.5]
  const scales = [1, 0.85, 0.7, 0.55, 0.4]

  for (const s of scales) {
    const w = Math.max(1, Math.round(sel.w * s))
    const h = Math.max(1, Math.round(sel.h * s))
    const out = document.createElement('canvas')
    out.width = w
    out.height = h
    const ctx = out.getContext('2d')
    if (!ctx) return null
    ctx.imageSmoothingQuality = 'high'
    ctx.drawImage(bg, sel.x, sel.y, sel.w, sel.h, 0, 0, w, h)
    ctx.drawImage(anno, sel.x, sel.y, sel.w, sel.h, 0, 0, w, h)

    for (const q of qualities) {
      const url = out.toDataURL('image/jpeg', q)
      const data = url.slice(url.indexOf(',') + 1)
      // base64 的长度换算回字节：每 4 个字符 3 个字节。
      const bytes = Math.floor((data.length * 3) / 4)
      if (bytes <= limit) return { data, width: w, height: h }
    }
  }
  return null
}

/**
 * 合成无损原图（PNG）。
 *
 * 与 composeFitted 的分工：那条路是「发出去」（要压到 460KB 内），
 * 这条路是「存下来 / 贴到桌面」—— 这两件事都不该有画质损失。
 */
function composeFullPng(sel: Rect): { data: string; width: number; height: number } | null {
  const bg = bgRef.value
  const anno = annoRef.value
  if (!bg || !anno) return null
  const w = Math.max(1, Math.round(sel.w))
  const h = Math.max(1, Math.round(sel.h))
  const out = document.createElement('canvas')
  out.width = w
  out.height = h
  const ctx = out.getContext('2d')
  if (!ctx) return null
  ctx.drawImage(bg, sel.x, sel.y, sel.w, sel.h, 0, 0, w, h)
  ctx.drawImage(anno, sel.x, sel.y, sel.w, sel.h, 0, 0, w, h)
  const url = out.toDataURL('image/png')
  return { data: url.slice(url.indexOf(',') + 1), width: w, height: h }
}

/** 保存对话框里的默认文件名。 */
function suggestedName(ext: string): string {
  const d = new Date()
  const p = (n: number) => String(n).padStart(2, '0')
  return `截屏-${d.getFullYear()}${p(d.getMonth() + 1)}${p(d.getDate())}-${p(d.getHours())}${p(d.getMinutes())}${p(d.getSeconds())}.${ext}`
}

/** 另存为：存无损 PNG。存完不退出会话 —— 用户往往还要再发一份。 */
async function saveToFile(): Promise<void> {
  const sel = selection.value
  if (!sel) return
  const full = composeFullPng(sel)
  if (!full) {
    fatal.value = '合成图片失败'
    return
  }
  const dest = await saveFile(suggestedName('png'))
  if (!dest) return
  try {
    const api = await getApi()
    await api.saveOverlay(full.data, dest)
    notify('已保存')
  } catch (e: any) {
    fatal.value = String(e?.message ?? e) || '保存失败'
  }
}

/**
 * 贴图：把这块画面钉在桌面上，然后收起覆盖层。
 *
 * 顺序不能反：PinOverlay 要用当前会话的显示器信息算窗口位置，
 * 会话一关就再也算不出来了。
 */
async function pinToScreen(): Promise<void> {
  const sel = selection.value
  if (!sel) return
  const full = composeFullPng(sel)
  if (!full) {
    fatal.value = '合成图片失败'
    return
  }
  try {
    const api = await getApi()
    await api.pinOverlay(
      displayIndex,
      full.data,
      full.width,
      full.height,
      Math.round(sel.x),
      Math.round(sel.y)
    )
    await api.cancelOverlay()
  } catch (e: any) {
    fatal.value = String(e?.message ?? e) || '贴图失败'
  }
}

/** Enter /「完成」：无损 PNG 写入剪贴板，不进聊天草稿。 */
async function finish(): Promise<void> {
  const sel = selection.value
  if (!sel || sel.w < 1 || sel.h < 1) return
  const full = composeFullPng(sel)
  if (!full) {
    fatal.value = '导出图片失败'
    return
  }
  try {
    const api = await getApi()
    await api.commitClipboard(full.data, full.width, full.height)
  } catch (e: any) {
    fatal.value = String(e?.message ?? e) || '复制到剪贴板失败'
  }
}

/** Ctrl+Enter /「发到聊天」：按聊天预算压 JPEG 后进草稿。 */
async function sendToChat(): Promise<void> {
  const sel = selection.value
  if (!sel || sel.w < 1 || sel.h < 1) return
  const fitted = composeFitted(sel)
  if (!fitted) {
    fatal.value = '这张图太大了，压到能发出去的大小失败了'
    return
  }
  try {
    const api = await getApi()
    await api.commitDraft(fitted.data, fitted.width, fitted.height)
  } catch (e: any) {
    fatal.value = String(e?.message ?? e) || '发送到聊天失败'
  }
}

// ---------------------------------------------------------------------------
// 快捷键
// ---------------------------------------------------------------------------

/** 方向键微调选区（Shift 加速 10 倍）。 */
function nudge(dx: number, dy: number): void {
  const s = selection.value
  if (!s) return
  const x = Math.max(0, Math.min(physW.value - s.w, s.x + dx))
  const y = Math.max(0, Math.min(physH.value - s.h, s.y + dy))
  selection.value = { x, y, w: s.w, h: s.h }
  paintBase()
}

/** 工具快捷键（与主流截屏工具的习惯对齐）。 */
const TOOL_KEYS: Record<string, Tool> = {
  v: 'select',
  r: 'rect',
  e: 'ellipse',
  l: 'line',
  a: 'arrow',
  p: 'pen',
  h: 'highlight',
  t: 'text',
  m: 'mosaic',
  b: 'blur',
  n: 'number',
  i: 'picker'
}

function onKey(e: KeyboardEvent): void {
  if (textBox.value) {
    // 焦点万一没落在输入框上（窗口焦点竞争），这一下算白按，但不能再
    // 静默吞掉后面的按键 —— 先把焦点找回来。
    if (e.target !== textInputRef.value) textInputRef.value?.focus({ preventScroll: true })
    return
  }
  const mod = e.ctrlKey || e.metaKey

  if (mod && e.key.toLowerCase() === 'z') {
    e.preventDefault()
    if (e.shiftKey) redo()
    else undo()
    return
  }
  if (mod && e.key.toLowerCase() === 'y') {
    e.preventDefault()
    redo()
    return
  }
  if (mod && e.key.toLowerCase() === 'a') {
    e.preventDefault()
    selectAll()
    return
  }
  if (mod && e.key.toLowerCase() === 's') {
    e.preventDefault()
    void saveToFile()
    return
  }
  // Ctrl+Enter：进聊天草稿（规格默认出口是剪贴板，聊天需显式动作）。
  if (mod && e.key === 'Enter') {
    e.preventDefault()
    if (scrolling.value) return
    void sendToChat()
    return
  }
  if (mod || e.altKey) return

  // F3 贴图：与常见截屏工具的习惯一致（按下就把图钉在桌面上）。
  if (e.key === 'F3') {
    e.preventDefault()
    if (scrolling.value) return
    void pinToScreen()
    return
  }

  if (e.key === 'Escape') {
    e.preventDefault()
    if (scrolling.value) {
      void cancelScrollMode()
      return
    }
    // 有选区 → 先退选区（还能重新框）；没有选区 → 退出整个截屏。
    if (selection.value) clearSelection()
    else void cancel()
    return
  }
  if (e.key === 'Enter') {
    e.preventDefault()
    if (scrolling.value) {
      void finishScroll()
      return
    }
    void finish()
    return
  }
  const step = e.shiftKey ? 10 : 1
  if (e.key === 'ArrowLeft') {
    e.preventDefault()
    nudge(-step, 0)
    return
  }
  if (e.key === 'ArrowRight') {
    e.preventDefault()
    nudge(step, 0)
    return
  }
  if (e.key === 'ArrowUp') {
    e.preventDefault()
    nudge(0, -step)
    return
  }
  if (e.key === 'ArrowDown') {
    e.preventDefault()
    nudge(0, step)
    return
  }

  const t = TOOL_KEYS[e.key.toLowerCase()]
  if (t) {
    e.preventDefault()
    tool.value = t
  }
}

function onResize(): void {
  viewW.value = window.innerWidth
  viewH.value = window.innerHeight
}

// ---------------------------------------------------------------------------
// 生命周期
// ---------------------------------------------------------------------------

/** 把底图拷一份到离屏画布，供取色与马赛克取样。 */
function buildClean(img: HTMLImageElement): void {
  const c = document.createElement('canvas')
  c.width = physW.value
  c.height = physH.value
  const ctx = c.getContext('2d', { willReadFrequently: true })
  if (!ctx) return
  ctx.drawImage(img, 0, 0, physW.value, physH.value)
  clean.value = c
}

onMounted(async () => {
  // 覆盖层窗口是透明的：去掉全局 body 的纸底/渐变，只让抓屏画布负责像素
  // （否则画布尚未铺满或滚动区域外会透出一块浅色底，同 PinWindow 的处理）。
  document.documentElement.style.background = 'transparent'
  document.body.style.background = 'transparent'
  window.addEventListener('keydown', onKey)
  window.addEventListener('resize', onResize)
  try {
    const api = await getApi()
    const img = await api.getOverlayImage(displayIndex)
    scale.value = img.scaleFactor || 1
    physW.value = img.width
    physH.value = img.height

    const el = new Image()
    await new Promise<void>((resolve, reject) => {
      el.onload = () => resolve()
      el.onerror = () => reject(new Error('底图解码失败'))
      el.src = `data:${img.mime};base64,${img.dataBase64}`
    })
    baseImg.value = el

    for (const c of [bgRef.value, annoRef.value]) {
      if (!c) continue
      c.width = physW.value
      c.height = physH.value
    }
    buildClean(el)
    if (img.hasPreset && (img.presetW ?? 0) > 0 && (img.presetH ?? 0) > 0) {
      selection.value = {
        x: Math.max(0, img.presetX ?? 0),
        y: Math.max(0, img.presetY ?? 0),
        w: Math.min(physW.value, img.presetW ?? 0),
        h: Math.min(physH.value, img.presetH ?? 0)
      }
    }
    paintBase()
    repaintAnnotations()
  } catch (e: any) {
    fatal.value = String(e?.message ?? e) || '截屏失败'
  } finally {
    // 无论成功失败都要让窗口显示出来 —— 否则用户看到的是一片死寂，
    // 错误提示也无处可看。
    try {
      const api = await getApi()
      await api.overlayReady(displayIndex)
    } catch {
      // 后端没准备好就算了。
    }
  }
})

onBeforeUnmount(() => {
  window.clearTimeout(toastTimer)
  stopScrollLoop()
  window.removeEventListener('keydown', onKey)
  window.removeEventListener('resize', onResize)
})
</script>

<template>
  <div class="overlay" :class="{ 'is-scrolling': scrolling }" @pointerleave="hideMag" @wheel="onWheel">
    <!-- 底图层：抓屏那一刻的画面 + 选区外的变暗 -->
    <canvas ref="bgRef" class="layer" :style="layerSizeStyle" />

    <!-- 交互层：标注画在这上面 -->
    <canvas
      ref="annoRef"
      class="layer layer--top"
      :style="{ ...layerSizeStyle, cursor: canvasCursor }"
      @pointerdown="onDown"
      @pointermove="onMove"
      @pointerup="onUp"
      @pointercancel="onUp"
      @dblclick="onDoubleClick"
    />

    <!-- 选区边框与八个控制点（用 DOM 画：边框、尺寸标签、缩放手柄都是它更省事） -->
    <div v-if="selection || hoverWindow" class="sel" :style="selBoxStyle">
      <div class="sel__tag" :class="{ 'sel__tag--inside': tagInside }">{{ selSizeText }}</div>
    </div>
    <template v-if="selection && tool === 'select'">
      <div
        v-for="h in handles"
        :key="h.key"
        class="handle"
        :class="`handle--${h.key}`"
        :style="h.style"
        @pointerdown="onHandleDown($event, h.key)"
        @pointermove="onHandleMove"
        @pointerup="onHandleUp"
        @pointercancel="onHandleUp"
      />
    </template>

    <!-- 文字输入：多行 + 随内容变大（textarea 才能换行，尺寸由 fitTextBox 算） -->
    <textarea
      v-if="textBox"
      ref="textInputRef"
      v-model="textValue"
      class="text-input"
      :style="textBoxStyle"
      :placeholder="TEXT_PLACEHOLDER"
      rows="1"
      wrap="off"
      autocomplete="off"
      spellcheck="false"
      @keydown="onTextKey"
      @keydown.esc="onTextEsc"
      @pointerdown.stop
      @click.stop
    />

    <!-- 放大镜 + 取色（B4 白底卡片：8×8 像素格 + 大写色值与坐标） -->
    <div v-show="mag" class="mag" :style="magStyle">
      <canvas ref="magRef" class="mag__canvas" width="112" height="88" />
      <div class="mag__meta">
        <span class="mag__hex">{{ magHex }}</span>
        <span class="mag__coord">{{ magCoord }}</span>
      </div>
    </div>

    <!-- B4 白色胶囊工具栏：工具 → 色板 → 撤销/重做/全屏 → 输出 → 取消/发聊天/复制完成 -->
    <div v-if="!scrolling" class="bar" :style="barStyle" role="toolbar" aria-label="截图标注工具栏">
      <button
        v-for="b in TOOL_BUTTONS"
        :key="b.t"
        class="bar__btn"
        :class="{ 'is-on': tool === b.t }"
        :data-tool="b.t"
        :title="b.title"
        :aria-label="b.title"
        @click="tool = b.t"
      >
        <Icon :name="b.icon" :size="15" />
      </button>

      <div class="bar__sep" />

      <button
        v-for="c in COLORS"
        :key="c"
        class="bar__swatch"
        :class="{ 'is-on': color.toUpperCase() === c }"
        :title="`颜色 ${c}`"
        :aria-label="`颜色 ${c}`"
        @click="color = c"
      >
        <i class="bar__swatch-dot" :style="{ background: c }" />
      </button>

      <div class="bar__sep" />

      <button class="bar__btn bar__btn--sm" title="撤销 (Ctrl+Z)" aria-label="撤销" :disabled="!annotations.length" @click="undo">
        <Icon name="rotateCcw" :size="15" />
      </button>
      <button class="bar__btn bar__btn--sm" title="重做 (Ctrl+Shift+Z)" aria-label="重做" :disabled="!redoStack.length" @click="redo">
        <Icon name="redo" :size="15" />
      </button>
      <button class="bar__btn bar__btn--sm" title="整块屏幕 (Ctrl+A)" aria-label="全屏选区" @click="selectAll">
        <Icon name="maximize" :size="15" />
      </button>

      <div class="bar__sep" />

      <!-- 输出：滚动长截图 / 另存为 / 贴图（都不直接进聊天草稿，与「发聊天」并列） -->
      <button
        v-if="scrollSupported"
        class="bar__btn bar__btn--sm"
        title="滚动长截图"
        aria-label="滚动长截图"
        :disabled="!selection && !scrolling"
        @click="startScroll"
      >
        <Icon name="scroll" :size="15" />
      </button>
      <button class="bar__btn bar__btn--sm" title="另存为 (Ctrl+S)" aria-label="另存为" :disabled="!selection || scrolling" @click="saveToFile">
        <Icon name="download" :size="15" />
      </button>
      <button class="bar__btn bar__btn--sm" title="贴图 (F3)" aria-label="贴图" :disabled="!selection || scrolling" @click="pinToScreen">
        <Icon name="pushpin" :size="15" />
      </button>

      <div class="bar__sep" />

      <button class="bar__btn bar__btn--cancel" title="取消 (Esc)" aria-label="取消" @click="cancel">
        <Icon name="x" :size="16" />
      </button>
      <button
        class="bar__pill bar__pill--chat"
        title="发到聊天 (Ctrl+Enter)"
        :disabled="!selection"
        @click="sendToChat"
      >
        <Icon name="send" :size="14" />
        <span>发聊天</span>
      </button>
      <button
        class="bar__pill bar__pill--done"
        title="复制并完成 (Enter)"
        :disabled="!selection || scrolling"
        @click="finish"
      >
        <Icon name="check" :size="15" />
        <span>复制完成</span>
      </button>
    </div>

    <!-- B4 顶部快捷键提示胶囊（KeyHintPill）：白底绿灰描边，顶部居中常驻 -->
    <div v-if="!fatal" class="key-hint">
      <template v-if="scrolling">滚动模式：在下方窗口滚轮拼长图 · Enter 完成滚动 · Esc 取消滚动</template>
      <template v-else>Enter 复制并完成 · Ctrl+Enter 发聊天 · F3 贴图 · Ctrl+S 另存为 · Esc 退出</template>
    </div>

    <div v-if="toast" class="toast">{{ toast }}</div>

    <div v-if="fatal" class="fatal">{{ fatal }}</div>
  </div>
</template>

<style scoped>
.overlay {
  position: relative;
  width: 100%;
  height: 100%;
  overflow: auto;
  /* 覆盖层不需要选中文本；双击也不该选中。 */
  user-select: none;
  cursor: crosshair;
}

.overlay.is-scrolling {
  cursor: default;
}

.layer {
  position: absolute;
  display: block;
}

.layer--top {
  z-index: 2;
}

/* 选区边框（B4 SelectionBorder #21C45E）：只画一圈亮绿边，内部保持清晰不遮挡。 */
.sel {
  position: absolute;
  z-index: 3;
  border: 1.5px solid #21c45e;
  pointer-events: none;
}

/* B4 SelSizeTag：选区左上外侧 8px，28px 高品牌绿胶囊，等宽白字「760 × 460 px」。 */
.sel__tag {
  position: absolute;
  left: 0;
  top: -36px;
  display: inline-flex;
  align-items: center;
  height: 28px;
  padding: 0 10px;
  border-radius: 8px;
  background: #16a34a;
  color: #ffffff;
  font-family: var(--font-mono);
  font-size: 11px;
  font-weight: 700;
  line-height: 1;
  white-space: nowrap;
  box-shadow: 0 2px 8px rgba(22, 163, 74, 0.25);
}

.sel__tag--inside {
  top: 8px;
  left: 8px;
}

/* B4 Handle：白心、品牌绿描边、圆角 3 的小方块；外圈透明热区保证好抓。 */
.handle {
  position: absolute;
  z-index: 4;
  width: 10px;
  height: 10px;
  margin: -5px 0 0 -5px;
  border: 1.5px solid #16a34a;
  border-radius: 3px;
  background: #ffffff;
  box-shadow: 0 0 0 3px rgba(255, 255, 255, 0);
  touch-action: none;
}

.handle:hover {
  background: #dcfce8;
}

.handle--nw,
.handle--se {
  cursor: nwse-resize;
}

.handle--ne,
.handle--sw {
  cursor: nesw-resize;
}

.handle--n,
.handle--s {
  cursor: ns-resize;
}

.handle--e,
.handle--w {
  cursor: ew-resize;
}

.text-input {
  position: absolute;
  /* 高于工具栏（6）：贴边输入时不能被工具栏压住。 */
  z-index: 7;
  /* 宽高由脚本按内容实时算（输入框随文字长），这里只管外观。
     padding / 字号 / 行高必须与 TEXT_PAD_*、TEXT_FONT_* 保持一致，
     否则算出来的尺寸套不住内容。 */
  box-sizing: border-box;
  margin: 0;
  padding: 4px 8px;
  border: 1px solid #16a34a;
  border-radius: 6px;
  background: rgba(255, 255, 255, 0.96);
  color: #182622;
  font-family: var(--font-body);
  /* 与落到画布上的文字完全一致（600 / 20 DIP）：输入时看到的就是最终效果。
     全局样式里 textarea 是 width: 100% 且字重 400，这里必须都盖掉。 */
  font-size: 20px;
  font-weight: 600;
  outline: none;
  /* 多行输入：不自动折行（宽度按最长的一行长），也不显示 resize 手柄 */
  white-space: pre;
  overflow: auto;
  resize: none;
  /* 覆盖层的 user-select: none 不能传染给输入框，否则改不了已输入的字符。 */
  user-select: text;
  cursor: text;
}

.text-input:focus {
  box-shadow: 0 0 0 3px rgba(22, 163, 74, 0.22);
}

/* B4 放大镜卡片（MagnifierLoupe）：128 宽白卡、#DBE5E0 描边、14 圆角，8×8 像素格 + 色值/坐标。 */
.mag {
  position: absolute;
  z-index: 8;
  display: flex;
  flex-direction: column;
  gap: 6px;
  width: 128px;
  padding: 8px;
  box-sizing: border-box;
  pointer-events: none;
  border: 1px solid #dbe5e0;
  border-radius: 14px;
  background: #ffffff;
  box-shadow: 0 5px 14px rgba(23, 53, 36, 0.12);
}

.mag__canvas {
  display: block;
  width: 112px;
  height: 88px;
  border-radius: 4px;
  background: #f3f6f4;
}

.mag__meta {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 4px;
  padding: 0 1px;
  font-family: var(--font-mono);
  line-height: 15px;
}

.mag__hex {
  font-size: 10px;
  font-weight: 700;
  color: #15803d;
}

.mag__coord {
  font-size: 9px;
  color: #8a9b94;
}

/* B4 AnnotationToolbar：1000×58 白胶囊（圆角 18、#DBE5E0 描边、10px padding、4px gap、柔和绿影）。
   没有选区时贴底部居中，有选区时贴着选区（见 barStyle）。 */
.bar {
  position: absolute;
  z-index: 6;
  left: 50%;
  bottom: 24px;
  transform: translateX(-50%);
  display: flex;
  align-items: center;
  gap: 4px;
  max-width: calc(100vw - 16px);
  padding: 10px;
  border: 1px solid #dbe5e0;
  border-radius: 18px;
  background: #ffffff;
  box-shadow:
    0 5px 14px rgba(23, 53, 36, 0.08),
    0 1px 3px rgba(23, 53, 36, 0.05);
  white-space: nowrap;
  overflow-x: auto;
  scrollbar-width: none;
}

.bar::-webkit-scrollbar {
  display: none;
}

.bar__sep {
  flex: 0 0 auto;
  width: 1px;
  height: 24px;
  background: #dbe5e0;
}

.bar__btn {
  flex: 0 0 auto;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 30px;
  height: 34px;
  border: none;
  border-radius: 9px;
  background: transparent;
  color: #3d5247;
  cursor: pointer;
  transition: background 0.12s ease, color 0.12s ease;
}

.bar__btn--sm {
  width: 28px;
}

.bar__btn--cancel {
  width: 32px;
  height: 36px;
  border-radius: 9px;
}

.bar__btn:hover:not(:disabled) {
  background: #f0f6f2;
  color: #15803d;
}

.bar__btn--cancel:hover {
  background: #fee2e2;
  color: #dc2626;
}

.bar__btn:disabled {
  opacity: 0.35;
  cursor: default;
}

.bar__btn.is-on {
  background: #dbfce8;
  color: #15803d;
}

/* B4 Swatch：24×34 热区里放 15px 圆点，选中态用深色外环（对应原稿首色 Dot 的深色描边）。 */
.bar__swatch {
  flex: 0 0 auto;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 24px;
  height: 34px;
  padding: 0;
  border: none;
  background: transparent;
  border-radius: 8px;
  cursor: pointer;
}

.bar__swatch:hover {
  background: #f0f6f2;
}

.bar__swatch-dot {
  display: block;
  width: 15px;
  height: 15px;
  border-radius: 50%;
}

.bar__swatch.is-on .bar__swatch-dot {
  box-shadow: 0 0 0 2px #ffffff, 0 0 0 3.5px #172621;
}

/* B4 右侧两枚文字胶囊：ToChatBtn（浅绿底绿字）与 CopyDoneBtn（品牌绿底白字）。 */
.bar__pill {
  flex: 0 0 auto;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  gap: 5px;
  height: 36px;
  border: none;
  border-radius: 10px;
  font-size: 11px;
  font-family: var(--font-body);
  white-space: nowrap;
  cursor: pointer;
  transition: background 0.12s ease;
}

.bar__pill:disabled {
  opacity: 0.4;
  cursor: default;
}

.bar__pill--chat {
  padding: 0 12px;
  background: #edf5f0;
  color: #15803d;
  font-weight: 600;
}

.bar__pill--chat:hover:not(:disabled) {
  background: #dcf5e6;
}

.bar__pill--done {
  padding: 0 14px;
  background: #16a34a;
  color: #ffffff;
  font-weight: 700;
  box-shadow: 0 2px 6px rgba(22, 163, 74, 0.22);
}

.bar__pill--done:hover:not(:disabled) {
  background: #15803d;
}

/* B4 KeyHintPill：顶部居中 34px 白胶囊（r=12、#DBE5E0 描边、11px #182622 文字），
   有选区时依然保留在顶部，不再压在屏幕正中央。 */
.key-hint {
  position: absolute;
  z-index: 5;
  top: 20px;
  left: 50%;
  transform: translateX(-50%);
  display: flex;
  align-items: center;
  height: 34px;
  padding: 0 18px;
  border: 1px solid #dbe5e0;
  border-radius: 12px;
  background: #ffffff;
  color: #182622;
  font-size: 11px;
  white-space: nowrap;
  pointer-events: none;
  box-shadow: 0 5px 14px rgba(23, 53, 36, 0.08);
}

/* 轻提示：贴在工具栏上方一点，不遮选区。 */
.toast {
  position: absolute;
  z-index: 9;
  left: 50%;
  bottom: 88px;
  transform: translateX(-50%);
  padding: 6px 14px;
  border-radius: 7px;
  background: rgba(20, 90, 40, 0.94);
  color: #fff;
  font-size: 13px;
  pointer-events: none;
}

.fatal {
  position: absolute;
  z-index: 9;
  left: 50%;
  top: 50%;
  transform: translate(-50%, -50%);
  max-width: 60%;
  padding: 12px 18px;
  border-radius: 8px;
  background: rgba(120, 20, 20, 0.94);
  color: #fff;
  font-size: 14px;
  text-align: center;
}
</style>
