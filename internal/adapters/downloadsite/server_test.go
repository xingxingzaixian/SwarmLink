package downloadsite

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/swarmlink/swarmlink/internal/adapters/config"
)

// 默认端口在 config 与 downloadsite 两处各写了一遍（适配器之间不能互相 import，
// 见红线 R2），因此用一条测试钉住重复：只改一边时，设置页显示的端口与实际
// 监听的端口会不一致，而这种偏差在界面上看不出任何异常。
func TestDefaultPortMatchesConfig(t *testing.T) {
	if got := config.Default().DownloadPage.Port; got != DefaultPort {
		t.Fatalf("config 默认端口 = %d，downloadsite.DefaultPort = %d，两处必须一致", got, DefaultPort)
	}
}

// newTestServer 构造一个「有包」的下载页，并返回包内容。
func newTestServer(t *testing.T) (*Server, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "swarmlink-1.2.3-installer.exe")
	data := "fake-installer-bytes"
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	s := New(Options{
		Enabled:     true,
		DisplayName: func() string { return "测试机" },
		Installer: func() (Installer, bool) {
			return Installer{
				Path:     path,
				Version:  "1.2.3",
				FileName: filepath.Base(path),
				Size:     int64(len(data)),
				SHA256:   "aabbccddeeff00112233445566778899",
			}, true
		},
	})
	return s, data
}

// 页面必须把「版本 + 下载入口」摆出来：这是用户唯一的操作路径。
func TestPageShowsVersionAndDownloadLink(t *testing.T) {
	s, _ := newTestServer(t)
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("状态码 = %d，期望 200", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	html := string(body)
	// 末尾的 </html> 同时是「模板完整执行完」的证据：模板报错时只会写出半页，
	// 而前面几个断言都在报错点之前，抓不到这种情况。
	for _, want := range []string{"1.2.3", `href="/download"`, "测试机", "下载", "</html>"} {
		if !strings.Contains(html, want) {
			t.Errorf("页面里缺少 %q", want)
		}
	}
}

// 下载响应必须是附件，且字节与磁盘上完全一致。
func TestDownloadServesInstallerBytes(t *testing.T) {
	s, data := newTestServer(t)
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/download")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("状态码 = %d，期望 200", resp.StatusCode)
	}
	if cd := resp.Header.Get("Content-Disposition"); !strings.Contains(cd, "attachment") {
		t.Errorf("Content-Disposition = %q，期望 attachment", cd)
	}
	body, _ := io.ReadAll(resp.Body)
	if string(body) != data {
		t.Fatalf("下载内容 = %q，期望 %q", body, data)
	}
}

// 没有安装包时要给出可操作的解释，而不是 404 一张白页。
func TestPageWithoutInstallerExplainsWhatToDo(t *testing.T) {
	s := New(Options{Installer: func() (Installer, bool) { return Installer{}, false }})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "还没有可分发的安装包") {
		t.Errorf("无包时页面应给出说明，实际内容：%s", body)
	}

	dl, err := http.Get(ts.URL + "/download")
	if err != nil {
		t.Fatal(err)
	}
	defer dl.Body.Close()
	if dl.StatusCode != http.StatusNotFound {
		t.Errorf("无包时下载状态码 = %d，期望 404", dl.StatusCode)
	}
}

// "/" 会兜住所有未注册路径，必须显式 404 —— 否则任何路径都返回 200 页面。
func TestUnknownPathIsNotFound(t *testing.T) {
	s, _ := newTestServer(t)
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/no-such-page")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("状态码 = %d，期望 404", resp.StatusCode)
	}
}

// 关掉开关后不再监听：这是「不想让任何人来取包」的唯一开关。
func TestApplyDisabledDoesNotListen(t *testing.T) {
	s := New(Options{Enabled: true, Port: 0})
	if err := s.Apply(false, 0); err != nil {
		t.Fatal(err)
	}
	st := s.Status()
	if st.Running || st.Port != 0 {
		t.Fatalf("关闭后仍在监听：%+v", st)
	}
	if s.URL() != "" {
		t.Fatalf("关闭后不该再有地址：%q", s.URL())
	}
}

// 地址必须带端口，且至少有一个可直接打开的（没有非回环网卡时退回回环）。
func TestLanURLsFallBackToLoopback(t *testing.T) {
	urls := lanURLs(18080)
	if len(urls) == 0 {
		t.Fatal("至少要给出一个地址")
	}
	if !strings.HasSuffix(urls[len(urls)-1], ":18080/") && !strings.HasSuffix(urls[0], ":18080/") {
		t.Fatalf("地址缺少端口：%v", urls)
	}
}

func TestHumanSize(t *testing.T) {
	cases := map[int64]string{
		0:          "—",
		512:        "512 B",
		1024:       "1.0 KB",
		1024 * 900: "900.0 KB",
		40 << 20:   "40.0 MB",
	}
	for in, want := range cases {
		if got := humanSize(in); got != want {
			t.Errorf("humanSize(%d) = %q，期望 %q", in, got, want)
		}
	}
}

// OpenInBrowser 只负责「取当前地址 + 转调注入的 opener」：平台分支已删除，
// 没注入时必须明确报错，而不是悄悄退化成某个 exec 命令。
func TestOpenInBrowserUsesInjectedOpener(t *testing.T) {
	s, _ := newTestServer(t)

	if err := s.OpenInBrowser(); err == nil || !strings.Contains(err.Error(), "没有运行") {
		t.Fatalf("未运行时应报「没有运行」，实际：%v", err)
	}

	const u = "http://127.0.0.1:39080/"
	s.mu.Lock()
	s.srv = &http.Server{}
	s.urls = []string{u}
	s.mu.Unlock()

	if err := s.OpenInBrowser(); err == nil || !strings.Contains(err.Error(), "未配置") {
		t.Fatalf("未注入 opener 时应报「未配置」，实际：%v", err)
	}

	var got string
	s.SetOpenURL(func(url string) error { got = url; return nil })
	if err := s.OpenInBrowser(); err != nil {
		t.Fatal(err)
	}
	if got != u {
		t.Errorf("opener 收到 %q，期望 %q", got, u)
	}
}
