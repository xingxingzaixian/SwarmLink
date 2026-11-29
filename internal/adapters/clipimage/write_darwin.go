//go:build darwin

package clipimage

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

// writePNGBytes 经 osascript 把 PNG 文件放进通用剪贴板。
//
// 不引额外依赖：macOS 自带 osascript；失败时返回明确错误。
func writePNGBytes(png []byte) error {
	dir, err := os.MkdirTemp("", "swarmlink-clip-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "shot.png")
	if err := os.WriteFile(path, png, 0o600); err != nil {
		return err
	}
	script := fmt.Sprintf(`set the clipboard to (read (POSIX file "%s") as «class PNGf»)`, path)
	cmd := exec.Command("osascript", "-e", script)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("clipimage: osascript: %w (%s)", err, string(out))
	}
	return nil
}
