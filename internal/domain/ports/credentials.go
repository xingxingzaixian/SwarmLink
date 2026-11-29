package ports

// 凭据存储端口（C-10）。
//
// 为什么令牌不进 config.toml：便携模式会把配置随盘带走，
// 明文令牌等于「拿到 U 盘就能冒充节点」。它也不该以明文躺在磁盘上 ——
// 具体的保护方式由适配器决定（Windows 上是 DPAPI）。
//
// 应用层只依赖这个接口，不关心它落在哪儿、怎么加密。

// CredentialServerToken 是服务端令牌在凭据存储里的名字。
const CredentialServerToken = "server.token"

// CredentialStore 是凭据的读写接口。
//
// 约定：
//   - Get 在「没有这一份」时返回 os.ErrNotExist 语义的错误；
//     调用方据此区分「没配过」与「读失败」——两者对用户的含义完全不同。
//   - Delete 幂等：不存在也算成功（清除按钮可能被连点两次）。
type CredentialStore interface {
	Put(name string, value []byte) error
	Get(name string) ([]byte, error)
	Delete(name string) error
	Has(name string) bool
}
