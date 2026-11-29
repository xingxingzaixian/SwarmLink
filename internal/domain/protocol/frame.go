package protocol

import "errors"

// 协议错误。
var (
	ErrBadMagic      = errors.New("protocol: bad magic")
	ErrFrameTooLarge = errors.New("protocol: frame exceeds max size")
	ErrShortFrame    = errors.New("protocol: short frame")
	ErrBadVersion    = errors.New("protocol: unsupported version")
)

// Frame 是 TCP 协议帧。
type Frame struct {
	Flags   byte
	Type    byte
	Payload []byte
}

// New 构造一个无标志的帧。
func New(t byte, payload []byte) Frame { return Frame{Type: t, Payload: payload} }

// EncodeFrame 把帧序列化成【可嵌套传输】的字节流。
//
// 用途：兜底中继（C-06）里，文件传输帧要装进服务端的 RELAY_DATA 载荷
// （服务端只做原样转发，不解析内容）。因此两端必须约定一个内层格式 ——
// 这里用最简的 [1B flags][1B type][payload...]，
// 不复用 TCP 的帧头（那个带 magic 与长度，套两层纯属浪费）。
func EncodeFrame(f Frame) []byte {
	buf := make([]byte, 0, 2+len(f.Payload))
	buf = append(buf, f.Flags, f.Type)
	buf = append(buf, f.Payload...)
	return buf
}

// DecodeFrame 解析 EncodeFrame 的产物。
func DecodeFrame(b []byte) (Frame, error) {
	if len(b) < 2 {
		return Frame{}, errors.New("protocol: 内层帧太短")
	}
	return Frame{Flags: b[0], Type: b[1], Payload: b[2:]}, nil
}

// IsKnownFlag 判断标志位是否已知。
func IsKnownFlag(f byte) bool { return f&^FlagKnownMask == 0 }
