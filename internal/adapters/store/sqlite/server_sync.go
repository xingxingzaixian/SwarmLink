package sqlite

import (
	"database/sql"
	"errors"
	"fmt"
)

// 服务端离线消息同步游标的持久化（C-01）。
//
// 只有一行：本机在服务端上的收件位置。多开 key 没有收益 —— 游标属于
// 「本机身份 × 这台服务端」，而身份变了游标本来就该从头开始。

// serverCursorKey 是唯一的游标键。
const serverCursorKey = "server_msg_cursor"

// ServerCursor 读取游标；从未写入过时返回 0。
func (m *Messages) ServerCursor() (int64, error) {
	var v int64
	err := m.db.QueryRow(`SELECT value FROM server_sync WHERE key = ?`, serverCursorKey).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("sqlite: read server cursor: %w", err)
	}
	return v, nil
}

// SetServerCursor 推进游标。只前进不后退：
// 乱序的重连或重复 ACK 不得把游标拉回去，否则已收过的消息会被重新拉一遍。
func (m *Messages) SetServerCursor(cursor int64) error {
	if cursor <= 0 {
		return nil
	}
	return m.db.Write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`
INSERT INTO server_sync(key, value) VALUES(?,?)
ON CONFLICT(key) DO UPDATE SET value = MAX(value, excluded.value)`,
			serverCursorKey, cursor)
		if err != nil {
			return fmt.Errorf("sqlite: set server cursor: %w", err)
		}
		return nil
	})
}
