package screencap

import (
	"bytes"
	"testing"

	"github.com/swarmlink/swarmlink/internal/domain/ports"
)

func TestCropRGBA(t *testing.T) {
	// 4x4，每像素 R=列号+1，便于核对裁剪结果
	img := ports.ScreenImage{Width: 4, Height: 4, Data: make([]byte, 4*4*4)}
	for y := 0; y < 4; y++ {
		for x := 0; x < 4; x++ {
			i := (y*4 + x) * 4
			img.Data[i] = byte(x + 1)
			img.Data[i+1] = byte(y + 1)
			img.Data[i+2] = 0
			img.Data[i+3] = 255
		}
	}

	out, err := CropRGBA(img, ports.PhysRect{X: 1, Y: 1, W: 2, H: 2})
	if err != nil {
		t.Fatalf("CropRGBA: %v", err)
	}
	if out.Width != 2 || out.Height != 2 {
		t.Fatalf("got %dx%d want 2x2", out.Width, out.Height)
	}
	// 左上像素应来自原图 (1,1) → R=2,G=2
	if out.Data[0] != 2 || out.Data[1] != 2 {
		t.Fatalf("pixel00 = %d,%d want 2,2", out.Data[0], out.Data[1])
	}
}

func TestCropRGBARejectsOutOfBounds(t *testing.T) {
	img := ports.ScreenImage{Width: 2, Height: 2, Data: bytes.Repeat([]byte{1, 0, 0, 255}, 4)}
	_, err := CropRGBA(img, ports.PhysRect{X: 1, Y: 1, W: 2, H: 2})
	if err == nil {
		t.Fatal("expected out-of-bounds error")
	}
}
