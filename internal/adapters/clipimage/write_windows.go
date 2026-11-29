//go:build windows

package clipimage

import (
	"fmt"
	"syscall"
	"unsafe"
)

var (
	user32                       = syscall.NewLazyDLL("user32.dll")
	kernel32                     = syscall.NewLazyDLL("kernel32.dll")
	procOpenClipboard            = user32.NewProc("OpenClipboard")
	procCloseClipboard           = user32.NewProc("CloseClipboard")
	procEmptyClipboard           = user32.NewProc("EmptyClipboard")
	procSetClipboardData         = user32.NewProc("SetClipboardData")
	procGlobalAlloc              = kernel32.NewProc("GlobalAlloc")
	procGlobalLock               = kernel32.NewProc("GlobalLock")
	procGlobalUnlock             = kernel32.NewProc("GlobalUnlock")
	procRegisterClipboardFormatW = user32.NewProc("RegisterClipboardFormatW")
)

const (
	gmemMoveable = 0x0002
	cfDib        = 8
)

// writePNGBytes：注册 "PNG" 剪贴板格式并写入（现代应用普遍识别）。
func writePNGBytes(png []byte) error {
	if len(png) == 0 {
		return fmt.Errorf("clipimage: empty png")
	}
	name, err := syscall.UTF16PtrFromString("PNG")
	if err != nil {
		return err
	}
	fmtID, _, _ := procRegisterClipboardFormatW.Call(uintptr(unsafe.Pointer(name)))
	if fmtID == 0 {
		return fmt.Errorf("clipimage: RegisterClipboardFormat PNG failed")
	}
	if r, _, _ := procOpenClipboard.Call(0); r == 0 {
		return fmt.Errorf("clipimage: OpenClipboard failed")
	}
	defer procCloseClipboard.Call()
	procEmptyClipboard.Call()

	h, _, _ := procGlobalAlloc.Call(gmemMoveable, uintptr(len(png)))
	if h == 0 {
		return fmt.Errorf("clipimage: GlobalAlloc failed")
	}
	ptr, _, _ := procGlobalLock.Call(h)
	if ptr == 0 {
		return fmt.Errorf("clipimage: GlobalLock failed")
	}
	copy((*[1 << 30]byte)(unsafe.Pointer(ptr))[:len(png):len(png)], png)
	procGlobalUnlock.Call(h)

	if r, _, _ := procSetClipboardData.Call(fmtID, h); r == 0 {
		return fmt.Errorf("clipimage: SetClipboardData failed (cf=%d, also tried as custom PNG)", fmtID)
	}
	_ = cfDib
	return nil
}
