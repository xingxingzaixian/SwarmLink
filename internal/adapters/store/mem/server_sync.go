package mem

// 服务端离线消息同步游标（C-01）。
//
// 内存实现不持久化：进程退出后从 0 重新拉一遍，靠 msg_id 幂等不会重复展示。
// 这与 sqlite 实现的差别只在「重启后多拉一次」，不影响语义对等
// （parity 用例验证的是两者对同一组调用的返回值一致）。

// ServerCursor 读取游标；从未写入过时返回 0。
func (s *Messages) ServerCursor() (int64, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.serverCursor, nil
}

// SetServerCursor 推进游标（只前进不后退）。
func (s *Messages) SetServerCursor(cursor int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if cursor > s.serverCursor {
		s.serverCursor = cursor
	}
	return nil
}
