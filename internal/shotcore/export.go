package shotcore

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/png"

	"github.com/swarmlink/swarmlink/internal/domain/ports"
)

// EncodePNG 把 RGBA ScreenImage 编成 PNG 字节。
func EncodePNG(img ports.ScreenImage) ([]byte, error) {
	if img.Width <= 0 || img.Height <= 0 || len(img.Data) != img.Width*img.Height*4 {
		return nil, fmt.Errorf("encode png: invalid image %dx%d len=%d", img.Width, img.Height, len(img.Data))
	}
	rgba := &image.RGBA{
		Pix:    img.Data,
		Stride: img.Width * 4,
		Rect:   image.Rect(0, 0, img.Width, img.Height),
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, rgba); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// ExportClipboard 把图写入剪贴板；不触碰 DraftSink。
func ExportClipboard(ctx context.Context, clip ports.ClipboardImage, img ports.ScreenImage) error {
	if clip == nil {
		return fmt.Errorf("export clipboard: nil ClipboardImage")
	}
	return clip.WritePNG(ctx, img)
}

// ExportDraft 把已编码图交给 DraftSink；不写剪贴板。
func ExportDraft(ctx context.Context, sink ports.DraftSink, img ports.EncodedImage) error {
	if sink == nil {
		return fmt.Errorf("export draft: nil DraftSink")
	}
	return sink.AcceptDraft(ctx, img)
}
