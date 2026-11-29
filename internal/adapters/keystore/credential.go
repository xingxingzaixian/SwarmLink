package keystore

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/swarmlink/swarmlink/internal/domain/ports"
)

// CredentialName 是服务端令牌在凭据存储里的名字（与端口常量同源，避免两处漂移）。
const CredentialName = ports.CredentialServerToken

// 凭据存储（服务端令牌等）。
//
// 为什么不复用 vault：vault 的语义是「一份身份」，文件名与熵都绑在身份上；
// 凭据是「多份、可能轮换、可能删除」的东西 —— 令牌换一台机器就失效，
// 用户还要能一键清掉。
//
// 为什么要有它：令牌是凭据，不能写进 config.toml（便携模式会随盘带走，
// 明文令牌等于「拿到 U 盘就能冒充节点」）。它也不该以明文躺在磁盘上：
// Windows 上用 DPAPI（与身份私钥同一套机器级保护），
// 其它平台退化为 0600 权限的文件 —— 这已经是该平台能给出的最好答案。

// credentialEntropy 是凭据专用的 DPAPI 附加熵。
//
// 与身份私钥的熵【必须不同】：熵是把密文绑定到用途上的，
// 用同一个熵就等于「身份密钥文件被当成凭据解」也能解开，反之亦然。
var credentialEntropy = []byte("swarmlink-credential-v1")

// Store 是凭据存储。
type Store struct {
	dir string
}

// NewStore 构造凭据存储（dir 为空表示不可用，所有调用都会报错）。
func NewStore(dir string) *Store { return &Store{dir: dir} }

// Put 写入一份凭据（同名覆盖）。
func (s *Store) Put(name string, value []byte) error {
	if name == "" {
		return errors.New("keystore: 凭据名不能为空")
	}
	if s.dir == "" {
		return errors.New("keystore: 未配置凭据目录")
	}
	if len(value) == 0 {
		return errors.New("keystore: 凭据内容不能为空")
	}
	blob, err := protectVaultWith(value, credentialEntropy)
	if err != nil {
		return fmt.Errorf("keystore: 保护凭据 %s: %w", name, err)
	}
	path := s.path(name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("keystore: mkdir: %w", err)
	}
	if err := os.WriteFile(path, blob, 0o600); err != nil {
		return fmt.Errorf("keystore: 写凭据 %s: %w", name, err)
	}
	return nil
}

// Get 读取一份凭据。
//
// 不存在时返回 os.ErrNotExist（调用方据此判断「没配过」，
// 而不是把它当成读失败 —— 两者对用户的含义完全不同）。
func (s *Store) Get(name string) ([]byte, error) {
	if s.dir == "" {
		return nil, os.ErrNotExist
	}
	blob, err := os.ReadFile(s.path(name))
	if err != nil {
		return nil, err
	}
	out, err := unprotectVaultWith(blob, credentialEntropy)
	if err != nil {
		return nil, fmt.Errorf("keystore: 解开凭据 %s: %w", name, err)
	}
	return out, nil
}

// Delete 删除一份凭据（不存在不算错：清除操作要幂等）。
func (s *Store) Delete(name string) error {
	if s.dir == "" {
		return nil
	}
	if err := os.Remove(s.path(name)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("keystore: 删除凭据 %s: %w", name, err)
	}
	return nil
}

// Has 报告某份凭据是否存在（不读内容）。
func (s *Store) Has(name string) bool {
	if s.dir == "" {
		return false
	}
	_, err := os.Stat(s.path(name))
	return err == nil
}

func (s *Store) path(name string) string {
	return filepath.Join(s.dir, "credentials", name)
}
