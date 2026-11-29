package ports

// ServerPeer 是服务端目录里的一条客户端记录（C-09）。
//
// 目录是【第三方转述】：没有签名、没有公钥，只能当「这台机器在线」的线索，
// 不能当身份凭据。因此合并进本地目录时状态是 discovered，
// 真要联系它仍然要走正常握手验签。
//
// 它的价值在「跨网段且没有种子」的场景：服务端知道谁在线，
// 客户端据此知道「值得试一次」，而不是对着空气广播。
type ServerPeer struct {
	// ClientID 是节点 ID 字符串（客户端上报时用的就是这个）。
	ClientID string
	Nickname string
	// Addr 是服务端看到的来源地址，跨网段时通常不可直连，
	// 但它能说明「对方在哪个网段」。
	Addr     string
	Version  string
	Enhanced bool
	// LastSeen 是服务端记录的最近上报时间（毫秒）。
	LastSeen int64
}
