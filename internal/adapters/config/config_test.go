package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// 数据目录的可切换性：SWARMLINK_DATA_DIR 一旦设置就必须生效且原样使用。
//
// 这条能力是有实际来源的：程序装在只读目录、或运行在写不了用户配置目录的
// 受限环境里时，「把数据放到我指定的地方」是唯一的出路。默认仍是用户配置
// 目录 —— 见 Dir 的说明（装到 Program Files 之后程序旁边同样不可写）。
func TestDirEnvOverride(t *testing.T) {
	want := filepath.Join(t.TempDir(), "custom-data")
	t.Setenv(EnvDataDir, want)

	got, err := Dir()
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("Dir() = %q，期望 %q", got, want)
	}
	// 数据库与配置文件都必须落在被覆盖的目录下，而不是各走各的。
	if db := DBPath(got); !filepath.IsAbs(db) || filepath.Dir(filepath.Dir(db)) != want {
		t.Fatalf("DBPath(%q) = %q，未落在覆盖目录下", got, db)
	}
	if p := Path(got); filepath.Dir(p) != want {
		t.Fatalf("Path(%q) = %q，未落在覆盖目录下", got, p)
	}
}

// 空白值不算设置：否则一个空的 SWARMLINK_DATA_DIR 会变成「当前工作目录」，
// 用户会莫名其妙发现数据跑到别处去了。
func TestDirEnvOverrideIgnoresBlank(t *testing.T) {
	t.Setenv(EnvDataDir, "   ")

	got, err := Dir()
	if err != nil {
		t.Fatal(err)
	}
	base, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(base, AppName); got != want {
		t.Fatalf("空白覆盖值应当回落到用户配置目录：Dir() = %q，期望 %q", got, want)
	}
}

// 托管目录必须与数据目录【解耦】：它跟着环境变量走，不受数据目录影响。
func TestVaultDirEnvOverride(t *testing.T) {
	want := filepath.Join(t.TempDir(), "vault")
	t.Setenv(EnvVaultDir, want)

	if got := VaultDir(t.TempDir()); got != want {
		t.Fatalf("VaultDir = %q，期望 %q", got, want)
	}
}

// 空白值不算设置：空的 SWARMLINK_VAULT_DIR 会变成「当前目录」，比不设更糟。
func TestVaultDirEnvOverrideIgnoresBlank(t *testing.T) {
	t.Setenv(EnvVaultDir, "   ")

	base := machineDataDir()
	if base == "" {
		t.Skip("本平台没有机器级目录基座")
	}
	if got, want := VaultDir(t.TempDir()), filepath.Join(base, AppName); got != want {
		t.Fatalf("VaultDir = %q，期望回落到平台默认 %q", got, want)
	}
}

// 解析结果与数据目录重合时必须禁用：一旦相同，「删数据目录」就等于「删身份」。
func TestVaultDirRejectsDataDirOverlap(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(EnvVaultDir, dir)

	if got := VaultDir(dir); got != "" {
		t.Fatalf("与数据目录重合时必须返回空串（禁用托管），得到 %q", got)
	}
	// 尾部分隔符不该骗过守卫（Clean 之后是同一个目录）
	if got := VaultDir(dir + string(filepath.Separator)); got != "" {
		t.Fatalf("尾部分隔符应视为同一目录，得到 %q", got)
	}
}

// 大小写不该骗过守卫。只在 Windows 上断言：其它平台的这两个路径本来就是不同目录，
// 断言会变成语义相反的场景（见 sameDir 的 GOOS 分支）。
func TestVaultDirRejectsDataDirOverlapCaseInsensitive(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("只有 Windows 的路径比较是大小写不敏感的")
	}
	dir := t.TempDir()
	t.Setenv(EnvVaultDir, strings.ToUpper(dir))

	if got := VaultDir(dir); got != "" {
		t.Fatalf("大小写不同的同一目录也必须禁用，得到 %q", got)
	}
}

// 平台基座必须是真实的机器级目录，而不是「两边一起错」：
// 把 ProgramData 指到临时目录，直接断言解析结果落在它下面。
func TestVaultDirUsesProgramDataOnWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("ProgramData 是 Windows 的约定")
	}
	fake := t.TempDir()
	t.Setenv("ProgramData", fake)
	t.Setenv(EnvVaultDir, "")

	if got, want := VaultDir(t.TempDir()), filepath.Join(fake, AppName); got != want {
		t.Fatalf("VaultDir = %q，期望 %q", got, want)
	}
}

// 提示设置的默认值与落盘往返。
//
// 默认语义是「提示音开、关闭时最小化到托盘【不勾选】」：后者不勾选就是
// 「每次关闭都问一句」的默认行为。
// bool 的 false 是合法值，绝不能在 applyDefaults 里用 `if x == 0` 那种手法
// 回填，否则用户勾上开关重启后会被强行取消。
func TestNotifyDefaultsAndRoundTrip(t *testing.T) {
	dir := t.TempDir()
	cfg, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Notify.Sound {
		t.Fatalf("提示音默认应开启，得到 %+v", cfg.Notify)
	}
	if cfg.Notify.MinimizeToTray {
		t.Fatalf("「关闭时最小化到托盘」默认应不勾选（默认询问），得到 %+v", cfg.Notify)
	}

	cfg.Notify.Sound = false
	cfg.Notify.MinimizeToTray = true
	if err := Save(dir, cfg); err != nil {
		t.Fatal(err)
	}

	back, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if back.Notify.Sound {
		t.Fatal("sound=false 没有落盘（重启后提示音会自己打开，用户会认为开关是坏的）")
	}
	if !back.Notify.MinimizeToTray {
		t.Fatal("minimize_to_tray=true 没有落盘（勾选后重启又变回询问）")
	}
}

// 老配置文件里没有 [notify] 段时必须补默认值，而不是退化成两者的零值。
func TestNotifyDefaultsOnLegacyConfig(t *testing.T) {
	dir := t.TempDir()
	legacy := []byte("[general]\ndisplay_name = \"老配置\"\n")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(Path(dir), legacy, 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Notify.Sound {
		t.Fatalf("老配置应补上提示音默认值 true，得到 %+v", cfg.Notify)
	}
	if cfg.Notify.MinimizeToTray {
		t.Fatalf("老配置应保持默认（不勾选 = 询问），得到 %+v", cfg.Notify)
	}
	if cfg.General.DisplayName != "老配置" {
		t.Fatalf("既有字段被覆盖：%q", cfg.General.DisplayName)
	}
}
