package wails

import "fmt"

// DownloadPageService 把「局域网客户端下载页」暴露给前端。
//
// 它只做两件事：取状态、在本机打开地址。页面本身由 downloadsite 适配器
// 直接渲染给【别的机器上的浏览器】，不经过 Wails，也不需要前端参与。
type DownloadPageService struct {
	d Deps
}

// Status 返回下载页的状态快照（设置页打开 / 保存后各拉一次）。
func (s *DownloadPageService) Status() DownloadPageDTO {
	if s.d.DownloadPage == nil {
		return DownloadPageDTO{}
	}
	return s.d.DownloadPage()
}

// Open 在本机默认浏览器打开下载页。
//
// 「别人能不能打开」只能由别人验证，但本机这一份至少能确认页面渲染正常、
// 地址与端口是对的 —— 这是保存设置后最省事的一次验证。
func (s *DownloadPageService) Open() error {
	if s.d.OpenDownloadPage == nil {
		return fmt.Errorf("下载页不可用")
	}
	return s.d.OpenDownloadPage()
}
