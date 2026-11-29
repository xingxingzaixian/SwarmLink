// Package downloadsite 提供「局域网客户端下载页」：同网段的机器用浏览器
// 打开 http://<本机IP>:<端口>/ 就能下载安装包，不需要先装客户端。
//
// 为什么值得一个独立适配器而不是塞进 Wails：
//   - 服务对象是【别的机器上的浏览器】，与桌面外壳无关；
//   - CLI 模式同样能起这个页面（组合根在 bootstrap，CLI 与 GUI 共用）；
//   - 页面只读、只分发一个固定文件，没有业务状态，放 app 层反而多一层跳转。
//
// 「在本机默认浏览器打开」属于桌面外壳的能力，由组合根以函数注入
// （GUI 注入 Wails 的 app.Browser.OpenURL），本包不认识 Wails，
// 也不再为各平台分别拼 rundll32 / xdg-open / open。
//
// 安全边界（与局域网更新同一个前提：内网可信）：
//   - 只用 GET/HEAD，不解析任何请求参数 —— 没有可注入的入口；
//   - 分发的永远是「本机缓存里那个安装包」，不接受路径参数，因此没有目录穿越；
//   - 端口绑定失败只是降级为「页面没起来」，绝不影响客户端本身。
package downloadsite

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/swarmlink/swarmlink/internal/version"
)

// DefaultPort 是下载页的默认端口。
//
// 三条避让规则：
//   - 不用 8080 / 8000 / 8888 这类通用端口 —— 开发机、代理、NAS 面板都在抢；
//   - 不用 2425 一带 —— 那是 P2P 的 TCP/UDP 监听区间（含回退），挤在一起
//     只会制造「端口被自己占用」的偶发故障；
//   - 低于 49152 —— Windows 的动态端口区间从这里开始，落在里面等于
//     和系统临时分配的端口掷骰子。
//
// 39080 在以上三条之外，也不对应任何常见服务，端口号本身没有语义。
const DefaultPort = 39080

// Installer 是本机可供下载的安装包快照。
type Installer struct {
	// Path 是磁盘上的绝对路径。
	Path string
	// Version 是包内版本号（文件名反解，与 UpdateApp 的命名规则同源）。
	Version string
	// FileName 是下载时呈现给浏览器的文件名。
	FileName string
	Size     int64
	SHA256   string
}

// InstallerFunc 返回当前可下载的包；false 表示本机暂时没有包。
//
// 做成回调而不是构造时快照：安装包会在运行期出现（别人把它推过来）或消失
// （运维清目录 / 放弃更新），页面必须每次访问都反映最新事实。
type InstallerFunc func() (Installer, bool)

// Options 是下载页的构造参数。
type Options struct {
	// Enabled 为假时只记录「已关闭」，不绑定端口。
	Enabled bool
	// Port 是首选端口；被占用时按 Fallback 依次向后尝试。
	Port int
	// Fallback 是端口回退次数（<=0 时按 1 处理）。
	Fallback int
	// DisplayName 返回本机显示名（页脚「由谁提供」）。
	DisplayName func() string
	Installer   InstallerFunc
	// OpenURL 用系统默认浏览器打开地址。由组合根通过 SetOpenURL 注入，
	// 未注入时 OpenInBrowser 返回明确错误（CLI 等无桌面外壳的场景）。
	OpenURL func(string) error
	Log     *slog.Logger
}

// Status 是下载页的状态快照（设置页展示用）。
type Status struct {
	Enabled  bool
	Running  bool
	Port     int
	URLs     []string
	Version  string
	FileName string
	Size     int64
	SHA256   string
	// Error 是最近一次绑定失败的原因；空串表示正常（或只是没开启）。
	Error string
}

// Server 是下载页的 HTTP 服务。
//
// 生命周期：Start 绑定端口并开始 Serve；Stop 释放；Apply 在设置项变化时
// 重新绑定（开关或端口都可以热切换，不需要重启整个客户端）。
type Server struct {
	opt Options
	lg  *slog.Logger

	mu      sync.Mutex
	ctx     context.Context
	srv     *http.Server
	ln      net.Listener
	done    chan struct{}
	port    int
	urls    []string
	lastErr string
}

// New 构造下载页服务（不会立刻监听）。
func New(opt Options) *Server {
	return &Server{opt: opt, lg: opt.Log}
}

// Start 按构造参数启动（通常由组合根在装配完成时调用）。
//
// 返回的 error 只用于日志/提示：下载页起不来说明端口被占，此时客户端
// 其余功能必须照常可用，因此调用方不应该因此终止启动。
func (s *Server) Start(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	s.mu.Lock()
	s.ctx = ctx
	enabled, port := s.opt.Enabled, s.opt.Port
	s.mu.Unlock()
	return s.Apply(enabled, port)
}

// Apply 按新的开关与端口重新绑定监听。
//
// 为什么不在保存配置时要求重启：这个页面只占一个 TCP 端口，重新绑定是
// 毫秒级动作，而「改完要看效果」恰恰是用户此刻的意图 —— 让他重启一次
// 才能确认地址，属于纯粹的多余步骤。
func (s *Server) Apply(enabled bool, port int) error {
	s.mu.Lock()
	// 开关与端口都没变、而且当前确实在按它运行 → 什么都别做。
	//
	// 这不是省一次判断：设置页每保存一次（哪怕只改了显示名）都会走到这里，
	// 无条件重绑会把正在下载安装包的连接全部掐断。
	sameEnabled := s.opt.Enabled == enabled
	samePort := port <= 0 || s.opt.Port == port
	if sameEnabled && samePort && (s.srv != nil || !enabled) {
		s.mu.Unlock()
		return nil
	}

	s.opt.Enabled = enabled
	if port > 0 {
		s.opt.Port = port
	}
	port = s.opt.Port
	s.closeLocked()
	if !enabled {
		s.lastErr = ""
		s.mu.Unlock()
		return nil
	}

	ln, err := listen(port, s.opt.Fallback)
	if err != nil {
		s.lastErr = err.Error()
		s.mu.Unlock()
		if s.lg != nil {
			s.lg.Warn("局域网下载页启动失败", "port", port, "err", err)
		}
		return fmt.Errorf("局域网下载页启动失败：%w", err)
	}

	srv := &http.Server{
		Handler: s.Handler(),
		// 只防「连上不说话 / 半截请求头」这类占坑连接。
		//
		// 刻意不设 WriteTimeout：它是整次响应的总时长，而这里要发的
		// 是几十 MB 的安装包，手机走 WiFi 时很容易超过任何合理值。
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
	done := make(chan struct{})
	ctx := s.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	s.srv, s.ln, s.done = srv, ln, done
	s.port = portOf(ln)
	s.urls = lanURLs(s.port)
	s.lastErr = ""
	urls := append([]string(nil), s.urls...)
	actualPort := s.port
	s.mu.Unlock()

	go func() {
		if serveErr := srv.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			s.setErr(serveErr)
		}
	}()
	go func() {
		select {
		case <-ctx.Done():
			// Close 而不是 Shutdown：进程要退出时不该为了一个还在下的
			// 安装包等下去（Shutdown 会一直等到连接结束）。
			_ = srv.Close()
		case <-done:
		}
	}()

	if s.lg != nil {
		s.lg.Info("局域网下载页已启动", "urls", urls, "port", actualPort)
	}
	return nil
}

// Stop 停止监听（幂等）。
func (s *Server) Stop() {
	s.mu.Lock()
	s.closeLocked()
	s.ctx = nil
	s.mu.Unlock()
}

// Status 返回状态快照。
func (s *Server) Status() Status {
	s.mu.Lock()
	st := Status{
		Enabled: s.opt.Enabled,
		Running: s.srv != nil,
		Port:    s.port,
		URLs:    append([]string(nil), s.urls...),
		Error:   s.lastErr,
	}
	installer := s.opt.Installer
	s.mu.Unlock()

	if installer != nil {
		if pkg, ok := installer(); ok {
			st.Version, st.FileName = pkg.Version, pkg.FileName
			st.Size, st.SHA256 = pkg.Size, pkg.SHA256
		}
	}
	return st
}

// URL 返回最适合展示给别人的地址（页面没起来时返回空串）。
//
// 多网卡时优先 192.168 / 10 / 172.16-31 这类内网地址：运维在别的机器上
// 打开它，VPN 或虚拟网卡的地址通常是打不通的。
func (s *Server) URL() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.srv == nil || len(s.urls) == 0 {
		return ""
	}
	return s.urls[0]
}

// SetOpenURL 注入「用系统默认浏览器打开地址」的能力。
//
// 组合根在 Wails App 创建之后才拿得到 app.Browser.OpenURL，而下载页在
// bootstrap 阶段就已构造，因此用 setter 而不是构造参数 —— 与组合根里
// overlayHost.SetApp(app) 是同一个道理。
func (s *Server) SetOpenURL(fn func(string) error) {
	s.mu.Lock()
	s.opt.OpenURL = fn
	s.mu.Unlock()
}

// OpenInBrowser 在本机默认浏览器里打开下载页（用于保存后立即确认效果）。
func (s *Server) OpenInBrowser() error {
	u := s.URL()
	if u == "" {
		return fmt.Errorf("下载页没有运行，请先开启该功能")
	}
	s.mu.Lock()
	open := s.opt.OpenURL
	s.mu.Unlock()
	if open == nil {
		return fmt.Errorf("未配置浏览器打开能力")
	}
	return open(u)
}

// closeLocked 关闭监听并清掉运行期字段（调用方必须持有 s.mu）。
func (s *Server) closeLocked() {
	if s.done != nil {
		close(s.done)
		s.done = nil
	}
	if s.srv != nil {
		_ = s.srv.Close()
		s.srv = nil
	}
	if s.ln != nil {
		_ = s.ln.Close()
		s.ln = nil
	}
	s.port = 0
	s.urls = nil
}

func (s *Server) setErr(err error) {
	s.mu.Lock()
	s.lastErr = err.Error()
	s.mu.Unlock()
	if s.lg != nil {
		s.lg.Warn("局域网下载页异常退出", "err", err)
	}
}

// Handler 返回路由（导出以便测试直接挂到 httptest 上）。
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handlePage)
	mux.HandleFunc("/download", s.handleDownload)
	mux.HandleFunc("/healthz", s.handleHealth)
	return mux
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(`{"ok":true}`))
}

// handlePage 渲染下载页。
//
// 路径不是 "/" 一律 404：ServeMux 的 "/" 会兜住所有未注册路径，
// 不显式拒绝的话任何路径都会回一张 200 的页面（对爬虫与排障都不友好）。
func (s *Server) handlePage(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "只支持 GET", http.StatusMethodNotAllowed)
		return
	}

	pkg, ok := s.installer()
	// 没有包时页脚回落到「正在提供服务的这一版」，而不是留一个空白的 v。
	data := pageData{
		AppName:  "蜂群",
		Version:  version.Version,
		HasPkg:   ok,
		Provider: s.providerName(),
	}
	if ok {
		data.Version = pkg.Version
		data.FileName = pkg.FileName
		data.Size = humanSize(pkg.Size)
		data.SHA256 = pkg.SHA256
		data.ShortSHA = shorten(pkg.SHA256, 16)
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodHead {
		return
	}
	if err := pageTemplate.Execute(w, data); err != nil && s.lg != nil {
		s.lg.Warn("渲染下载页失败", "err", err)
	}
}

// handleDownload 把安装包发给浏览器。
//
// 用 ServeContent 而不是自己 io.Copy：它顺带处理 Range / If-Modified-Since，
// 手机下载中断后能续传 —— 内网 WiFi 掉线是常态，几十 MB 重下很恼人。
func (s *Server) handleDownload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "只支持 GET", http.StatusMethodNotAllowed)
		return
	}
	pkg, ok := s.installer()
	if !ok {
		http.Error(w, "本机暂无可下载的安装包", http.StatusNotFound)
		return
	}
	f, err := os.Open(pkg.Path)
	if err != nil {
		if s.lg != nil {
			s.lg.Warn("打开安装包失败", "path", pkg.Path, "err", err)
		}
		http.Error(w, "安装包读取失败，请稍后重试", http.StatusInternalServerError)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.IsDir() {
		http.Error(w, "安装包读取失败，请稍后重试", http.StatusInternalServerError)
		return
	}

	name := pkg.FileName
	if name == "" {
		// FileName 由调用方给（它与局域网更新的命名规则同源）；缺失时退回
		// 磁盘上的真实名字，免得在非 Windows 平台写死一个 .exe。
		name = filepath.Base(pkg.Path)
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", name))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, name, st.ModTime(), f)
}

func (s *Server) installer() (Installer, bool) {
	s.mu.Lock()
	fn := s.opt.Installer
	s.mu.Unlock()
	if fn == nil {
		return Installer{}, false
	}
	return fn()
}

func (s *Server) providerName() string {
	s.mu.Lock()
	fn := s.opt.DisplayName
	s.mu.Unlock()
	if fn == nil {
		return ""
	}
	return fn()
}

// listen 在 [port, port+fallback) 里找第一个能绑的端口。
func listen(port, fallback int) (net.Listener, error) {
	if port <= 0 {
		port = DefaultPort
	}
	if fallback < 1 {
		fallback = 1
	}
	var lastErr error
	for i := 0; i < fallback; i++ {
		ln, err := net.Listen("tcp", fmt.Sprintf("0.0.0.0:%d", port+i))
		if err == nil {
			return ln, nil
		}
		lastErr = err
	}
	return nil, fmt.Errorf("端口 %d..%d 都被占用: %w", port, port+fallback-1, lastErr)
}

func portOf(ln net.Listener) int {
	if addr, ok := ln.Addr().(*net.TCPAddr); ok {
		return addr.Port
	}
	return 0
}

// lanURLs 列出本机所有可用于访问的 IPv4 地址。
//
// 不做「只留一个最好看的」的过滤：一台机器同时接办公网与设备网是常态，
// 用户需要看到全部候选（页面上按内网地址优先排序）。
func lanURLs(port int) []string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return []string{loopbackURL(port)}
	}
	seen := map[string]bool{}
	var out []string
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipNet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip4 := ipNet.IP.To4()
			if ip4 == nil || ip4.IsLoopback() || ip4.IsLinkLocalUnicast() {
				continue
			}
			s := ip4.String()
			if seen[s] {
				continue
			}
			seen[s] = true
			out = append(out, fmt.Sprintf("http://%s:%d/", s, port))
		}
	}
	if len(out) == 0 {
		return []string{loopbackURL(port)}
	}
	// 内网地址排前面：它们最可能是别人真正能打开的地址。
	sort.SliceStable(out, func(i, j int) bool {
		return privateRank(out[i]) < privateRank(out[j])
	})
	return out
}

func loopbackURL(port int) string { return fmt.Sprintf("http://127.0.0.1:%d/", port) }

// privateRank 给地址打个「典型内网」分数，越小越优先。
func privateRank(u string) int {
	switch {
	case containsPrefix(u, "http://192.168."):
		return 0
	case containsPrefix(u, "http://10."):
		return 1
	case containsPrefix(u, "http://172."):
		return 2
	default:
		return 3
	}
}

func containsPrefix(s, prefix string) bool {
	return len(s) >= len(prefix) && s[:len(prefix)] == prefix
}
