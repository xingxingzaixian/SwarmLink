package screencap

import (
	"fmt"

	"github.com/swarmlink/swarmlink/internal/domain/ports"
)

// CropRGBA 从整幅 RGBA ScreenImage 中裁出物理像素矩形。
//
// 矩形必须完全落在图像内；越界返回 error（不静默夹紧，避免滚动词边框悄悄错位）。
func CropRGBA(img ports.ScreenImage, r ports.PhysRect) (ports.ScreenImage, error) {
	if r.W <= 0 || r.H <= 0 {
		return ports.ScreenImage{}, fmt.Errorf("crop: empty rect %+v", r)
	}
	if r.X < 0 || r.Y < 0 || r.X+r.W > img.Width || r.Y+r.H > img.Height {
		return ports.ScreenImage{}, fmt.Errorf("crop: rect %+v outside %dx%d", r, img.Width, img.Height)
	}
	if len(img.Data) != img.Width*img.Height*4 {
		return ports.ScreenImage{}, fmt.Errorf("crop: invalid image buffer")
	}

	out := make([]byte, r.W*r.H*4)
	srcStride := img.Width * 4
	dstStride := r.W * 4
	for row := 0; row < r.H; row++ {
		srcOff := ((r.Y + row) * srcStride) + r.X*4
		dstOff := row * dstStride
		copy(out[dstOff:dstOff+dstStride], img.Data[srcOff:srcOff+dstStride])
	}
	return ports.ScreenImage{Width: r.W, Height: r.H, Data: out}, nil
}
