package wails

import (
	"os"
	"sync"
	"testing"
	"time"

	"github.com/swarmlink/swarmlink/internal/adapters/config"
	"github.com/swarmlink/swarmlink/internal/app"
	"github.com/swarmlink/swarmlink/internal/domain/ports"
	"github.com/swarmlink/swarmlink/internal/infra/clock"
	"github.com/swarmlink/swarmlink/internal/infra/eventbus"
)

// fakeCredentials 是凭据存储的内存替身。
type fakeCredentials struct {
	mu    sync.Mutex
	items map[string][]byte
}

func newFakeCredentials() *fakeCredentials {
	return &fakeCredentials{items: map[string][]byte{}}
}

func (f *fakeCredentials) Put(name string, value []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.items[name] = append([]byte(nil), value...)
	return nil
}

func (f *fakeCredentials) Get(name string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.items[name]
	if !ok {
		return nil, os.ErrNotExist
	}
	return append([]byte(nil), v...), nil
}

func (f *fakeCredentials) Delete(name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.items, name)
	return nil
}

func (f *fakeCredentials) Has(name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.items[name]
	return ok
}

// 令牌只进系统凭据：存、读、清除都要对，而且【不能】被空值覆盖。
func TestServerServiceTokenLifecycle(t *testing.T) {
	creds := newFakeCredentials()
	svc := &ServerService{d: Deps{Credentials: creds}}

	if err := svc.SetToken("  tok-123  "); err != nil {
		t.Fatalf("SetToken: %v", err)
	}
	got, err := creds.Get(ports.CredentialServerToken)
	if err != nil {
		t.Fatalf("凭据未落库: %v", err)
	}
	if string(got) != "tok-123" {
		t.Fatalf("令牌应去掉首尾空格后保存，读到 %q", got)
	}
	if st := svc.TokenState(); !st.Stored {
		t.Fatal("TokenState 应报告已保存")
	}

	// 空令牌是误操作，不该把已有的一份清掉。
	if err := svc.SetToken("   "); err == nil {
		t.Fatal("空令牌应被拒绝")
	}
	if !creds.Has(ports.CredentialServerToken) {
		t.Fatal("空令牌不应影响已保存的凭据")
	}

	if err := svc.ClearToken(); err != nil {
		t.Fatalf("ClearToken: %v", err)
	}
	if st := svc.TokenState(); st.Stored {
		t.Fatal("清除后不应再报告已保存")
	}
	// 清除必须幂等。
	if err := svc.ClearToken(); err != nil {
		t.Fatalf("重复清除应成功: %v", err)
	}
}

// 设置页读到的服务端配置必须是配置文件的真实值，且不回显令牌。
func TestSettingsGetIncludesServerSection(t *testing.T) {
	cfg := config.Default()
	cfg.Server.Enabled = true
	cfg.Server.Addr = "10.0.0.1:2426"
	cfg.Server.AutoDiscover = false
	cfg.Server.DiscoverAddrs = []string{"10.0.0.2:9555"}
	cfg.Server.Interval = config.Duration(30 * time.Second)
	cfg.Server.TLS = true

	dto := (&SettingsService{cfg: cfg}).Get()
	if !dto.ServerEnabled || dto.ServerAddr != "10.0.0.1:2426" || dto.ServerAutoDiscover {
		t.Fatalf("服务端开关/地址映射不对：%+v", dto)
	}
	if dto.ServerIntervalSec != 30 || !dto.ServerTLS {
		t.Fatalf("间隔/TLS 映射不对：%+v", dto)
	}
	if len(dto.ServerDiscoverAddrs) != 1 || dto.ServerDiscoverAddrs[0] != "10.0.0.2:9555" {
		t.Fatalf("发现地址映射不对：%v", dto.ServerDiscoverAddrs)
	}
}

// 状态 DTO 把「接入状态 + 策略 + 授权」平铺给前端；策略未知时不能假装是零值策略。
func TestServerServiceStatusMapsPolicyAndLicense(t *testing.T) {
	sa := app.NewServerApp(clock.NewFake(time.Unix(1_700_000_000, 0)), eventbus.New(), nil)
	sa.OnServerEndpoint(ports.ServerEndpoint{
		Addr: "10.0.0.1:2426", Name: "增强服务", Fingerprint: "fp", Edition: "enterprise",
	})
	sa.OnServerState(ports.ServerStateConnected, "已连接")
	sa.OnServerInfo(ports.ServerPolicy{
		MaxFileSize: 2 << 30, ContentQuotaBytes: 20 << 30,
		InfoItemLimit: 2000, MessageRetentionDays: 30, PresenceIntervalSec: 20,
	}, ports.ServerLicense{Edition: "企业版", Valid: true})

	dto := (&ServerService{d: Deps{Server: sa}}).Status()
	if dto.State != ports.ServerStateConnected || dto.Name != "增强服务" {
		t.Fatalf("状态映射不对：%+v", dto)
	}
	if !dto.PolicyKnown || dto.MaxFileSize != 2<<30 || dto.InfoItemLimit != 2000 {
		t.Fatalf("策略映射不对：%+v", dto)
	}
	if !dto.LicenseValid || dto.LicenseEdition != "企业版" {
		t.Fatalf("授权映射不对：%+v", dto)
	}

	// 未接入时给出明确的 disabled，而不是零值状态（前端据此画「未启用」）。
	empty := (&ServerService{d: Deps{}}).Status()
	if empty.State != ports.ServerStateDisabled || empty.PolicyKnown {
		t.Fatalf("未接入时的状态不对：%+v", empty)
	}
}
