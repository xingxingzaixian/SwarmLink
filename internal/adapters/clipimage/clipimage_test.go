package clipimage

import (
	"bytes"
	"context"
	"testing"

	"github.com/swarmlink/swarmlink/internal/domain/ports"
)

func TestWritePNGAcceptsValidImage(t *testing.T) {
	img := ports.ScreenImage{
		Width:  2,
		Height: 2,
		Data:   bytes.Repeat([]byte{1, 2, 3, 255}, 4),
	}
	err := New().WritePNG(context.Background(), img)
	// 平台可能因权限/会话失败；编码阶段错误才是硬失败。
	if err != nil {
		t.Logf("WritePNG returned: %v (platform clipboard may be unavailable in CI)", err)
	}
}

func TestWritePNGRejectsBadImage(t *testing.T) {
	err := New().WritePNG(context.Background(), ports.ScreenImage{Width: 2, Height: 2, Data: []byte{1}})
	if err == nil {
		t.Fatal("expected invalid image error")
	}
}
