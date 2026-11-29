package downloadsite

import (
	"fmt"
	"html/template"
)

// pageData 是下载页模板的数据。
type pageData struct {
	AppName  string
	Version  string
	HasPkg   bool
	FileName string
	Size     string
	SHA256   string
	ShortSHA string
	Provider string
}

// pageTemplate 在包初始化时解析一次：页面是固定的，逐次解析既慢又
// 把「模板有语法错误」推到运行期的第一次访问。
var pageTemplate = template.Must(template.New("download-page").Parse(pageHTML))

// humanSize 把字节数写成页面上的可读大小。
func humanSize(n int64) string {
	if n <= 0 {
		return "—"
	}
	const unit = 1024
	units := []string{"B", "KB", "MB", "GB", "TB"}
	v := float64(n)
	i := 0
	for v >= unit && i < len(units)-1 {
		v /= unit
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%d B", n)
	}
	return fmt.Sprintf("%.1f %s", v, units[i])
}

// shorten 截断摘要用于展示（完整值放在 title 里，供复制核对）。
func shorten(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// pageHTML 是下载页。
//
// 刻意内联 CSS/SVG、不引任何外部资源：这个页面存在的前提就是「网络可能
// 只有局域网」，一张引 CDN 的页面在离线环境里会退化成裸 HTML。
const pageHTML = `<!DOCTYPE html>
<html lang="zh-CN">
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width, initial-scale=1" />
<meta name="robots" content="noindex" />
<title>下载{{.AppName}}客户端</title>
<style>
  :root {
    color-scheme: dark;
    --bg: #0f0723;
    --card: rgba(30, 20, 58, 0.72);
    --line: rgba(167, 139, 250, 0.22);
    --text: #efeaff;
    --muted: #a99cc9;
    --accent: #8b5cf6;
    --accent-2: #22d3ee;
  }
  * { box-sizing: border-box; }
  html, body { height: 100%; }
  body {
    margin: 0;
    padding: 32px 18px;
    display: flex;
    align-items: center;
    justify-content: center;
    font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", "PingFang SC",
      "Hiragino Sans GB", "Microsoft YaHei", "Noto Sans CJK SC", sans-serif;
    color: var(--text);
    background:
      radial-gradient(900px 500px at 12% -10%, rgba(139, 92, 246, 0.34), transparent 62%),
      radial-gradient(700px 460px at 100% 0%, rgba(34, 211, 238, 0.16), transparent 58%),
      linear-gradient(160deg, #1a0d33 0%, #120a26 45%, #0b0518 100%);
    background-attachment: fixed;
    -webkit-font-smoothing: antialiased;
  }
  .card {
    width: 100%;
    max-width: 560px;
    padding: 34px 32px 26px;
    border: 1px solid var(--line);
    border-radius: 22px;
    background: var(--card);
    backdrop-filter: blur(14px);
    box-shadow: 0 30px 70px rgba(0, 0, 0, 0.45);
  }
  .brand {
    display: flex;
    align-items: center;
    gap: 10px;
    font-size: 13px;
    letter-spacing: 0.14em;
    text-transform: uppercase;
    color: var(--muted);
  }
  .brand svg { display: block; }
  h1 {
    margin: 20px 0 8px;
    font-size: 27px;
    line-height: 1.25;
    letter-spacing: 0.01em;
  }
  .lead {
    margin: 0 0 22px;
    font-size: 14px;
    line-height: 1.7;
    color: var(--muted);
  }
  .pkg {
    display: grid;
    gap: 10px;
    padding: 16px 18px;
    border: 1px solid var(--line);
    border-radius: 14px;
    background: rgba(12, 6, 26, 0.42);
    margin-bottom: 20px;
  }
  .row {
    display: flex;
    align-items: baseline;
    justify-content: space-between;
    gap: 16px;
    font-size: 13px;
    color: var(--muted);
  }
  .row b { color: var(--text); font-weight: 600; }
  .row code {
    font-family: ui-monospace, SFMono-Regular, "Cascadia Code", Consolas, monospace;
    font-size: 12px;
    color: #c4b5fd;
    word-break: break-all;
    text-align: right;
  }
  .btn {
    display: flex;
    align-items: center;
    justify-content: center;
    gap: 10px;
    width: 100%;
    padding: 15px 18px;
    border-radius: 13px;
    font-size: 15px;
    font-weight: 600;
    color: #120725;
    text-decoration: none;
    background: linear-gradient(120deg, #a78bfa 0%, #22d3ee 100%);
    box-shadow: 0 14px 34px rgba(139, 92, 246, 0.3);
    transition: transform 0.15s ease, box-shadow 0.15s ease;
  }
  .btn:hover { transform: translateY(-1px); box-shadow: 0 18px 40px rgba(139, 92, 246, 0.4); }
  .btn:active { transform: translateY(0); }
  .steps {
    margin: 24px 0 0;
    padding: 0;
    list-style: none;
    display: grid;
    gap: 10px;
    font-size: 13px;
    line-height: 1.65;
    color: var(--muted);
  }
  .steps li { display: flex; gap: 10px; }
  .steps .n {
    flex: 0 0 auto;
    width: 19px;
    height: 19px;
    margin-top: 1px;
    border-radius: 50%;
    border: 1px solid var(--line);
    font-size: 11px;
    line-height: 18px;
    text-align: center;
    color: #c4b5fd;
  }
  .empty {
    padding: 18px;
    border: 1px dashed rgba(251, 191, 36, 0.45);
    border-radius: 14px;
    background: rgba(251, 191, 36, 0.07);
    font-size: 14px;
    line-height: 1.7;
    color: #fcd34d;
  }
  .empty b { color: #fde68a; }
  footer {
    margin-top: 26px;
    padding-top: 16px;
    border-top: 1px solid rgba(167, 139, 250, 0.14);
    font-size: 12px;
    line-height: 1.7;
    color: #8b7fa8;
    display: flex;
    flex-wrap: wrap;
    gap: 6px 12px;
    justify-content: space-between;
  }
  @media (max-width: 480px) {
    .card { padding: 26px 20px 20px; border-radius: 18px; }
    h1 { font-size: 22px; }
  }
</style>
</head>
<body>
  <main class="card">
    <div class="brand">
      <svg width="20" height="20" viewBox="0 0 24 24" fill="none" aria-hidden="true">
        <path d="M12 2.6 20.2 7v10L12 21.4 3.8 17V7z" stroke="#a78bfa" stroke-width="1.4" stroke-linejoin="round"/>
        <circle cx="12" cy="12" r="2.4" fill="#22d3ee"/>
        <path d="M12 9.6V5.4M12 14.4v4.2M9.9 10.8 6.3 8.7M14.1 13.2l3.6 2.1" stroke="#a78bfa" stroke-width="1.2" stroke-linecap="round"/>
      </svg>
      <span>{{.AppName}} · SwarmLink</span>
    </div>

    <h1>下载客户端</h1>
    <p class="lead">无中心的内网聊天与文件分享工具。装好即用，不需要注册账号，也不依赖互联网。</p>

    {{if .HasPkg}}
    <div class="pkg">
      <div class="row"><span>版本</span><b>v{{.Version}}</b></div>
      <div class="row"><span>大小</span><b>{{.Size}}</b></div>
      <div class="row"><span>SHA-256</span><code title="{{.SHA256}}">{{.ShortSHA}}</code></div>
    </div>

    <a class="btn" href="/download" download rel="noopener">
      <svg width="17" height="17" viewBox="0 0 24 24" fill="none" aria-hidden="true">
        <path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4M7 10l5 5 5-5M12 15V3"
          stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"/>
      </svg>
      下载安装包（{{.FileName}}）
    </a>

    <ol class="steps">
      <li><span class="n">1</span><span>下载完成后双击安装包，按提示完成安装。</span></li>
      <li><span class="n">2</span><span>首次启动会生成这台机器自己的身份，之后即可与同网段的同事互相发现。</span></li>
      <li><span class="n">3</span><span>若提示「未知发布者」，选择「仍要运行」—— 本安装包由内网节点直接分发，没有公网签名。</span></li>
    </ol>
    {{else}}
    <div class="empty">
      这台机器上还没有可分发的安装包。<br />
      请在已安装 {{.AppName}} 的机器上打开 <b>设置 → 客户端下载</b> 查看是否有包；
      安装包会在安装时自动留存在数据目录的 <b>updates</b> 子目录里。
    </div>
    {{end}}

    <footer>
      <span>{{if .Provider}}由 {{.Provider}} 提供 · {{end}}仅限局域网访问</span>
      <span>v{{.Version}}</span>
    </footer>
  </main>
</body>
</html>
`
