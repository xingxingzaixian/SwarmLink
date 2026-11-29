package keystore

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// 凭据必须做到三件事：写得进、读得对、删得掉；
// 并且【不能以明文躺在磁盘上】（Windows 上是 DPAPI 保护的结果）。
func TestCredentialStoreRoundTrip(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(dir)

	if s.Has(CredentialName) {
		t.Fatal("新目录里不该有凭据")
	}
	if _, err := s.Get(CredentialName); err == nil {
		t.Fatal("不存在的凭据应返回错误（调用方据此区分「没配过」）")
	}

	const secret = "s3cr3t-token"
	if err := s.Put(CredentialName, []byte(secret)); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if !s.Has(CredentialName) {
		t.Fatal("Has 应为 true")
	}
	got, err := s.Get(CredentialName)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if string(got) != secret {
		t.Fatalf("读回的凭据不对：%q", got)
	}

	// Windows 上必须是 DPAPI 密文（其它平台只有文件权限保护，
	// 明文落盘是该平台能给出的最好答案，因此只在这里断言）。
	if runtime.GOOS == "windows" {
		raw, err := os.ReadFile(filepath.Join(dir, "credentials", CredentialName))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), secret) {
			t.Fatal("凭据不应以明文落盘")
		}
	}

	// 删除必须幂等：清除按钮可能被连点两次。
	if err := s.Delete(CredentialName); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if err := s.Delete(CredentialName); err != nil {
		t.Fatalf("重复 Delete 应成功: %v", err)
	}
	if s.Has(CredentialName) {
		t.Fatal("删除后不该再存在")
	}
}

// 覆盖写：同名凭据应当替换而不是追加（令牌会轮换）。
func TestCredentialStoreOverwrites(t *testing.T) {
	s := NewStore(t.TempDir())
	if err := s.Put(CredentialName, []byte("old")); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(CredentialName, []byte("new")); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(CredentialName)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "new" {
		t.Fatalf("覆盖写失败，读到 %q", got)
	}
}
