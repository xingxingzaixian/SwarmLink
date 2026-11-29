// Package clipimage 把 ScreenImage 写入系统剪贴板（PNG）。
//
// 由组合根注入给 ScreenshotService；红线 R2 下 wails 不得直接 import 本包以外的适配器互调。
package clipimage

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/png"

	"github.com/swarmlink/swarmlink/internal/domain/ports"
)

// Writer 实现 ports.ClipboardImage。
type Writer struct{}

// New 构造剪贴板写入器。
func New() *Writer { return &Writer{} }

// WritePNG 编码为 PNG 后交给平台粘贴板。
func (w *Writer) WritePNG(ctx context.Context, img ports.ScreenImage) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	raw, err := encodePNG(img)
	if err != nil {
		return err
	}
	return writePNGBytes(raw)
}

func encodePNG(img ports.ScreenImage) ([]byte, error) {
	if img.Width <= 0 || img.Height <= 0 || len(img.Data) != img.Width*img.Height*4 {
		return nil, fmt.Errorf("clipimage: invalid image")
	}
	rgba := &image.RGBA{Pix: img.Data, Stride: img.Width * 4, Rect: image.Rect(0, 0, img.Width, img.Height)}
	var buf bytes.Buffer
	if err := png.Encode(&buf, rgba); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
