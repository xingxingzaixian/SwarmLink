package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/swarmlink/swarmlink/internal/domain/identity"
	"github.com/swarmlink/swarmlink/internal/infra/clock"
	"github.com/swarmlink/swarmlink/internal/version"
)

// newTestUpdateApp 构造一个只用于「重启后结算」的实例。
//
// 不调用 Start：那会拉起后台循环并立刻发 DNS/UDP，而这些用例只关心
// loadPersistLocked 这一个纯函数式的结算逻辑。
func newTestUpdateApp(t *testing.T, dir string) *UpdateApp {
	t.Helper()
	a := NewUpdateApp(identity.NodeID{}, nil, nil, dir, clock.New(), nil)
	return a
}

func writePersist(t *testing.T, dir string, p updatePersist) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "updates"), 0o755); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "updates", "state.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// 「上次退出时正在安装，这次启动版本已经变了」= 成功。
// 必须清掉状态文件，否则每次启动都会重放这段判断。
func TestLoadPersistSuccessClearsState(t *testing.T) {
	dir := t.TempDir()
	writePersist(t, dir, updatePersist{
		Phase:         string(UpdateApplying),
		TargetVersion: version.Version,
		SourcePeerID:  "1122334455667788",
	})

	a := newTestUpdateApp(t, dir)
	a.mu.Lock()
	a.loadPersistLocked()
	a.mu.Unlock()

	if a.st.Phase == UpdateFailed {
		t.Fatalf("版本已经是目标版本，不应判定为失败：%+v", a.st)
	}
	if _, err := os.Stat(filepath.Join(dir, "updates", "state.json")); !os.IsNotExist(err) {
		t.Fatalf("成功后应删除 state.json，err=%v", err)
	}
}

// 「上次退出时正在安装，这次启动版本没变」= 失败：必须拉黑来源并累加次数。
// 这是「装完还是旧版 → 再拉一次」死循环的唯一刹车。
func TestLoadPersistFailureBlacklistsSource(t *testing.T) {
	dir := t.TempDir()
	writePersist(t, dir, updatePersist{
		Phase:         string(UpdateApplying),
		TargetVersion: "9.9.9",
		SourcePeerID:  "1122334455667788",
		FailedCount:   1,
	})

	a := newTestUpdateApp(t, dir)
	a.mu.Lock()
	a.loadPersistLocked()
	a.mu.Unlock()

	if a.st.Phase != UpdateFailed {
		t.Fatalf("phase=%q want %q", a.st.Phase, UpdateFailed)
	}
	if a.attempted != 2 {
		t.Fatalf("attempted=%d want 2", a.attempted)
	}
	id, err := identity.ParseNodeID("1122334455667788")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := a.fail[id]; !ok {
		t.Fatal("失败后必须拉黑来源，否则下一轮会再拉一次同样的包")
	}
}

// 非 applying 状态不做任何结算：用户只是关掉过应用，没有半途而废的安装。
func TestLoadPersistIgnoresNonApplying(t *testing.T) {
	dir := t.TempDir()
	writePersist(t, dir, updatePersist{Phase: string(UpdateReady), TargetVersion: "9.9.9"})

	a := newTestUpdateApp(t, dir)
	a.mu.Lock()
	a.loadPersistLocked()
	a.mu.Unlock()

	if a.st.Phase != UpdateIdle {
		t.Fatalf("phase=%q want idle", a.st.Phase)
	}
	if len(a.fail) != 0 {
		t.Fatal("非安装态不应拉黑任何来源")
	}
}

// 安装包文件名必须带版本号：源节点靠它确认「手上的包就是我广播的那个版本」。
func TestUpdateInstallerName(t *testing.T) {
	got := UpdateInstallerName("1.2.3")
	if got != "swarmlink-1.2.3-installer"+UpdateInstallExt() {
		t.Fatalf("got %q", got)
	}
}

// 文件名与版本号必须能互相反解：下载页要靠它证明「给出的是哪一版」。
func TestParseInstallerName(t *testing.T) {
	v, ok := parseInstallerName(UpdateInstallerName("1.2.3"))
	if !ok || v != "1.2.3" {
		t.Fatalf("反解 = %q, %v；期望 1.2.3, true", v, ok)
	}
	bad := []string{
		"",
		"swarmlink-installer" + UpdateInstallExt(),
		"swarmlink-xx-installer" + UpdateInstallExt(),
		"swarmlink-1.2.3.zip",
		"other-1.2.3-installer" + UpdateInstallExt(),
	}
	for _, name := range bad {
		if v, ok := parseInstallerName(name); ok {
			t.Errorf("%q 不该被识别为安装包（得到 %q）", name, v)
		}
	}
}

// writeInstaller 在 updates/ 下写一个假的安装包。
func writeInstaller(t *testing.T, dir, ver string, size int) {
	t.Helper()
	updates := filepath.Join(dir, "updates")
	if err := os.MkdirAll(updates, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(updates, UpdateInstallerName(ver)), make([]byte, size), 0o644); err != nil {
		t.Fatal(err)
	}
}

// 下载页优先分发「与当前运行版本一致」的包：它与局域网更新用的是同一份货。
func TestLocalInstallerPrefersCurrentVersion(t *testing.T) {
	dir := t.TempDir()
	writeInstaller(t, dir, version.Version, 128)
	writeInstaller(t, dir, "1.0.0", 64)

	pkg, ok := newTestUpdateApp(t, dir).LocalInstaller()
	if !ok {
		t.Fatal("updates/ 里有包时应当可分发")
	}
	if pkg.Version != version.Version {
		t.Fatalf("version=%q，期望优先当前版本 %q", pkg.Version, version.Version)
	}
	if pkg.Size != 128 {
		t.Fatalf("size=%d want 128", pkg.Size)
	}
	if len(pkg.SHA256) != 64 {
		t.Fatalf("sha256 长度 = %d，期望 64", len(pkg.SHA256))
	}
	if pkg.FileName != UpdateInstallerName(version.Version) {
		t.Fatalf("fileName=%q", pkg.FileName)
	}
}

// 没有当前版本的包时退到版本最高的那个：刚手工升级过的机器仍能给别人装。
func TestLocalInstallerFallsBackToHighestCached(t *testing.T) {
	dir := t.TempDir()
	writeInstaller(t, dir, "1.0.0", 64)
	writeInstaller(t, dir, "1.5.0", 96)

	pkg, ok := newTestUpdateApp(t, dir).LocalInstaller()
	if !ok {
		t.Fatal("应当退回到最新的缓存包")
	}
	if pkg.Version != "1.5.0" {
		t.Fatalf("version=%q want 1.5.0", pkg.Version)
	}
}

// 目录不存在 / 空目录都必须安静地报告「没有包」，而不是让下载页崩掉。
func TestLocalInstallerWithoutPackage(t *testing.T) {
	if _, ok := newTestUpdateApp(t, t.TempDir()).LocalInstaller(); ok {
		t.Fatal("空目录不该声称有包")
	}
}
