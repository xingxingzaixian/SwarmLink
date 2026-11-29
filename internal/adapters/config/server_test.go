package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestServerDefaults(t *testing.T) {
	c := Default()
	if !c.Server.Enabled {
		t.Fatal("上报必须默认开启（FR-C-02）")
	}
	if !c.Server.AutoDiscover {
		t.Fatal("自动发现应默认开启")
	}
	if len(c.Server.DiscoverAddrs) != 2 {
		t.Fatalf("默认探测地址 = %v", c.Server.DiscoverAddrs)
	}
	if c.Server.Interval.Std() != 20*time.Second {
		t.Fatalf("默认间隔 = %s", c.Server.Interval.Std())
	}
}

func TestServerSectionRoundTrip(t *testing.T) {
	dir := t.TempDir()
	cfg := Default()
	cfg.Server.Enabled = false
	cfg.Server.Addr = "10.0.0.5:9443"
	cfg.Server.AutoDiscover = false
	cfg.Server.TLS = true
	cfg.Server.Interval = Duration(30 * time.Second)
	if err := Save(dir, cfg); err != nil {
		t.Fatal(err)
	}

	got, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got.Server.Enabled || got.Server.AutoDiscover || !got.Server.TLS {
		t.Fatalf("布尔开关未保持：%+v", got.Server)
	}
	if got.Server.Addr != "10.0.0.5:9443" || got.Server.Interval.Std() != 30*time.Second {
		t.Fatalf("字段未保持：%+v", got.Server)
	}
}

// 老配置文件没有 [server] 段：升级后必须按默认值「开启」，
// 否则存量用户永远等不到上报（也说明默认值不能靠 applyDefaults 回填）。
func TestLegacyConfigGetsServerDefaults(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.toml"),
		[]byte("[general]\ndisplay_name = \"旧配置\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Server.Enabled || !got.Server.AutoDiscover {
		t.Fatalf("旧配置应继承默认上报设置：%+v", got.Server)
	}
}

func TestServerIntervalFloor(t *testing.T) {
	cfg := Default()
	cfg.Server.Interval = Duration(time.Second)
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Interval.Std() != 5*time.Second {
		t.Fatalf("间隔应被抬到 5s，实际 %s", cfg.Server.Interval.Std())
	}
}

func TestServerTokenEnvOverride(t *testing.T) {
	cfg := Default()
	cfg.Server.Token = "from-file"
	t.Setenv(EnvServerToken, " from-env ")
	if got := cfg.ServerToken(); got != "from-env" {
		t.Fatalf("token = %q", got)
	}
	t.Setenv(EnvServerToken, "")
	if got := cfg.ServerToken(); got != "from-file" {
		t.Fatalf("token = %q", got)
	}
}
