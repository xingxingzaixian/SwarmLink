// Package swc 实现「蜂群服务端增强版」（swarm-core）的接入与上报。
//
// 它和本仓的 P2P 协议（SL v2）是两套完全独立的线上协议：
// 魔数 SWC1、10 字节头、控制报文 JSON、内容帧裸字节。
// 放在独立包而不是复用 domain/protocol，是因为两者版本节奏不同：
// 服务端升级不应牵动 P2P 兼容性，反之亦然（服务端方案 §5.4）。
package swc

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// Magic 是 TCP 流对齐魔数（"SWC1"）。
var Magic = [4]byte{'S', 'W', 'C', '1'}

const (
	// Version 是当前 SWC 协议版本。
	Version = 1
	// HeaderSize = Magic(4) + Type(1) + Flags(1) + Length(4)。
	HeaderSize = 10
	// MaxFrameSize 与服务端保持一致（8 MB），超过即视为协议违规。
	MaxFrameSize = 8 << 20
)

// 帧类型（与服务端 internal/protocol/frame.go 对齐）。
const (
	TypeHello        byte = 0x01
	TypeHelloAck     byte = 0x02
	TypeAuth         byte = 0x03
	TypeAuthAck      byte = 0x04
	TypePresenceReg  byte = 0x05
	TypePresenceAck  byte = 0x06
	TypeSyncReq      byte = 0x07
	TypeSyncResp     byte = 0x08
	TypeHeartbeat    byte = 0x09
	TypeHeartbeatAck byte = 0x0A
	TypeError        byte = 0x0B
	TypeBye          byte = 0x0C

	// 离线消息托管（C-01）。
	TypeMsgSend    byte = 0x10
	TypeMsgSendAck byte = 0x11
	TypeMsgDeliver byte = 0x12
	TypeMsgAck     byte = 0x13

	// 共享索引托管（C-02）。
	//
	// 注意：这四个名字与 internal/domain/protocol 里的 P2P 报文同名，
	// 但【报文形状不同】（服务端用 reason + share 对象，P2P 用 error +
	// name/owner）。共用名字只是方便对照，结构体各写各的。
	TypeSharePublish    byte = 0x20
	TypeSharePublishAck byte = 0x21
	TypeShareIndexReq   byte = 0x22
	TypeShareIndexResp  byte = 0x23
	TypeShareRemove     byte = 0x24
	TypeShareRemoveAck  byte = 0x25
	TypeShareListReq    byte = 0x26
	TypeShareListResp   byte = 0x27

	// 内容托管（C-03 上传 / C-04 回源下载）。
	// BLOB_CHUNK / BLOB_DATA 是裸字节帧：这里只认帧头，载荷不进 JSON。
	//
	// 类型号必须与服务端 internal/protocol/frame.go 逐个对齐，
	// 而且【顺序也要对齐】：服务端是 INIT → CHUNK → FINISH → GET → RELEASE → USAGE，
	// 少写一段会让后面每一个类型号都错位（症状是「上传成功但回源下载读不出东西」，
	// 而不是任何显式报错）。改这里之前先对照服务端那张表。
	TypeBlobInit       byte = 0x30
	TypeBlobInitAck    byte = 0x31
	TypeBlobChunk      byte = 0x32
	TypeBlobFinish     byte = 0x33
	TypeBlobFinishAck  byte = 0x34
	TypeBlobGet        byte = 0x35
	TypeBlobGetHead    byte = 0x36
	TypeBlobData       byte = 0x37
	TypeBlobGetEnd     byte = 0x38
	TypeBlobRelease    byte = 0x39
	TypeBlobReleaseAck byte = 0x3A
	TypeBlobUsageReq   byte = 0x3B
	TypeBlobUsageResp  byte = 0x3C

	// 群消息广播（C-05）。
	// GROUP_MSG 既是实时推送，也是离线补齐（SYNC_RESP.messages 里 group_id 非空）
	// 的另一条来路；两者最终都交给同一个应用层落库入口去重。
	TypeGroupMembersSet byte = 0x40
	TypeGroupSub        byte = 0x41
	TypeGroupUnsub      byte = 0x42
	TypeGroupSend       byte = 0x43
	TypeGroupSendAck    byte = 0x44
	TypeGroupMsg        byte = 0x45
	TypeGroupMembersAck byte = 0x46

	// 兜底中继（C-06）与服务端目录（C-09）。
	TypeRelayOpen    byte = 0x50
	TypeRelayOpenAck byte = 0x51
	TypeRelayData    byte = 0x52
	TypeRelayClose   byte = 0x53

	TypePeerListReq  byte = 0x60
	TypePeerListResp byte = 0x61
)

// ErrBadFrame 表示对端不是 SWC 服务端或流已错位。
var ErrBadFrame = errors.New("swc: bad frame")

// Frame 是一帧原始报文。
type Frame struct {
	Type    byte
	Flags   byte
	Payload []byte
}

// WriteFrame 写入一帧。
func WriteFrame(w io.Writer, typ byte, payload []byte) error {
	if len(payload) > MaxFrameSize {
		return fmt.Errorf("swc: frame too large: %d", len(payload))
	}
	head := make([]byte, HeaderSize)
	copy(head, Magic[:])
	head[4] = typ
	head[5] = 0
	binary.BigEndian.PutUint32(head[6:], uint32(len(payload)))
	if _, err := w.Write(head); err != nil {
		return err
	}
	if len(payload) == 0 {
		return nil
	}
	_, err := w.Write(payload)
	return err
}

// ReadFrame 读取一帧。长度超过 MaxFrameSize 直接报错并断连（防内存炸弹）。
func ReadFrame(r io.Reader) (Frame, error) {
	head := make([]byte, HeaderSize)
	if _, err := io.ReadFull(r, head); err != nil {
		return Frame{}, err
	}
	if head[0] != Magic[0] || head[1] != Magic[1] || head[2] != Magic[2] || head[3] != Magic[3] {
		return Frame{}, ErrBadFrame
	}
	n := binary.BigEndian.Uint32(head[6:])
	if n > MaxFrameSize {
		return Frame{}, fmt.Errorf("swc: frame too large: %d", n)
	}
	payload := make([]byte, n)
	if n > 0 {
		if _, err := io.ReadFull(r, payload); err != nil {
			return Frame{}, err
		}
	}
	return Frame{Type: head[4], Flags: head[5], Payload: payload}, nil
}
