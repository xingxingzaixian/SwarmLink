package swc

import "testing"

// serverFrameTypes 是服务端帧类型号的快照。
//
// 来源：swarm-core/internal/protocol/frame.go（服务端仓库）。
// 这份表存在的唯一理由：类型号错位是【静默故障】——
// 上传会「成功」但回源下载读不出东西，报错指向完全无关的地方。
// 少写一段（曾经漏过 BLOB_GET）就会让后面每一个类型号整体偏移，
// 所以这里逐个比对，而不是只比对首尾。
var serverFrameTypes = map[string]byte{
	// 核心
	"TypeHello":        0x01,
	"TypeHelloAck":     0x02,
	"TypeAuth":         0x03,
	"TypeAuthAck":      0x04,
	"TypePresenceReg":  0x05,
	"TypePresenceAck":  0x06,
	"TypeSyncReq":      0x07,
	"TypeSyncResp":     0x08,
	"TypeHeartbeat":    0x09,
	"TypeHeartbeatAck": 0x0A,
	"TypeError":        0x0B,
	"TypeBye":          0x0C,
	// 离线消息（C-01）
	"TypeMsgSend":    0x10,
	"TypeMsgSendAck": 0x11,
	"TypeMsgDeliver": 0x12,
	"TypeMsgAck":     0x13,
	// 共享索引（C-02）
	"TypeSharePublish":    0x20,
	"TypeSharePublishAck": 0x21,
	"TypeShareIndexReq":   0x22,
	"TypeShareIndexResp":  0x23,
	"TypeShareRemove":     0x24,
	"TypeShareRemoveAck":  0x25,
	"TypeShareListReq":    0x26,
	"TypeShareListResp":   0x27,
	// 内容托管（C-03/C-04）：注意 GET 段在 RELEASE 之前
	"TypeBlobInit":       0x30,
	"TypeBlobInitAck":    0x31,
	"TypeBlobChunk":      0x32,
	"TypeBlobFinish":     0x33,
	"TypeBlobFinishAck":  0x34,
	"TypeBlobGet":        0x35,
	"TypeBlobGetHead":    0x36,
	"TypeBlobData":       0x37,
	"TypeBlobGetEnd":     0x38,
	"TypeBlobRelease":    0x39,
	"TypeBlobReleaseAck": 0x3A,
	"TypeBlobUsageReq":   0x3B,
	"TypeBlobUsageResp":  0x3C,
	// 群广播（C-05）
	"TypeGroupMembersSet": 0x40,
	"TypeGroupSub":        0x41,
	"TypeGroupUnsub":      0x42,
	"TypeGroupSend":       0x43,
	"TypeGroupSendAck":    0x44,
	"TypeGroupMsg":        0x45,
	"TypeGroupMembersAck": 0x46,
	// 兜底中继（C-06）与服务端目录（C-09）
	"TypeRelayOpen":    0x50,
	"TypeRelayOpenAck": 0x51,
	"TypeRelayData":    0x52,
	"TypeRelayClose":   0x53,
	"TypePeerListReq":  0x60,
	"TypePeerListResp": 0x61,
}

func TestFrameTypesMatchServerContract(t *testing.T) {
	client := map[string]byte{
		"TypeHello":           TypeHello,
		"TypeHelloAck":        TypeHelloAck,
		"TypeAuth":            TypeAuth,
		"TypeAuthAck":         TypeAuthAck,
		"TypePresenceReg":     TypePresenceReg,
		"TypePresenceAck":     TypePresenceAck,
		"TypeSyncReq":         TypeSyncReq,
		"TypeSyncResp":        TypeSyncResp,
		"TypeHeartbeat":       TypeHeartbeat,
		"TypeHeartbeatAck":    TypeHeartbeatAck,
		"TypeError":           TypeError,
		"TypeBye":             TypeBye,
		"TypeMsgSend":         TypeMsgSend,
		"TypeMsgSendAck":      TypeMsgSendAck,
		"TypeMsgDeliver":      TypeMsgDeliver,
		"TypeMsgAck":          TypeMsgAck,
		"TypeSharePublish":    TypeSharePublish,
		"TypeSharePublishAck": TypeSharePublishAck,
		"TypeShareIndexReq":   TypeShareIndexReq,
		"TypeShareIndexResp":  TypeShareIndexResp,
		"TypeShareRemove":     TypeShareRemove,
		"TypeShareRemoveAck":  TypeShareRemoveAck,
		"TypeShareListReq":    TypeShareListReq,
		"TypeShareListResp":   TypeShareListResp,
		"TypeBlobInit":        TypeBlobInit,
		"TypeBlobInitAck":     TypeBlobInitAck,
		"TypeBlobChunk":       TypeBlobChunk,
		"TypeBlobFinish":      TypeBlobFinish,
		"TypeBlobFinishAck":   TypeBlobFinishAck,
		"TypeBlobGet":         TypeBlobGet,
		"TypeBlobGetHead":     TypeBlobGetHead,
		"TypeBlobData":        TypeBlobData,
		"TypeBlobGetEnd":      TypeBlobGetEnd,
		"TypeBlobRelease":     TypeBlobRelease,
		"TypeBlobReleaseAck":  TypeBlobReleaseAck,
		"TypeBlobUsageReq":    TypeBlobUsageReq,
		"TypeBlobUsageResp":   TypeBlobUsageResp,
		"TypeGroupMembersSet": TypeGroupMembersSet,
		"TypeGroupSub":        TypeGroupSub,
		"TypeGroupUnsub":      TypeGroupUnsub,
		"TypeGroupSend":       TypeGroupSend,
		"TypeGroupSendAck":    TypeGroupSendAck,
		"TypeGroupMsg":        TypeGroupMsg,
		"TypeGroupMembersAck": TypeGroupMembersAck,
		"TypeRelayOpen":       TypeRelayOpen,
		"TypeRelayOpenAck":    TypeRelayOpenAck,
		"TypeRelayData":       TypeRelayData,
		"TypeRelayClose":      TypeRelayClose,
		"TypePeerListReq":     TypePeerListReq,
		"TypePeerListResp":    TypePeerListResp,
	}

	for name, want := range serverFrameTypes {
		got, ok := client[name]
		if !ok {
			t.Errorf("客户端缺少帧类型 %s（服务端为 0x%02X）", name, want)
			continue
		}
		if got != want {
			t.Errorf("%s 类型号错位：客户端 0x%02X，服务端 0x%02X", name, got, want)
		}
	}
	for name := range client {
		if _, ok := serverFrameTypes[name]; !ok {
			t.Errorf("客户端多出帧类型 %s（服务端没有对应项，多半是拼错了名字）", name)
		}
	}
}
