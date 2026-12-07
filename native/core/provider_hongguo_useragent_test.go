package core

import "testing"

// TestHostNeedsDesktopUserAgent 红果官网对移动端 UA 的 /player/ 页直接返回 404，
// 只有桌面 UA 能拿到页面，因此这里必须命中；其它站点不受影响。
func TestHostNeedsDesktopUserAgent(t *testing.T) {
	for _, host := range []string{"hongguoduanju.com", "www.hongguoduanju.com", "HONGGUODUANJU.COM"} {
		if !hostNeedsDesktopUserAgent(host) {
			t.Fatalf("%s 应使用桌面 UA", host)
		}
	}
	for _, host := range []string{"fqnovel.com", "v5-gzb2-reading-video.qznovelvod.com", "127.0.0.1", ""} {
		if hostNeedsDesktopUserAgent(host) {
			t.Fatalf("%s 不应覆盖 UA", host)
		}
	}
	if desktopUserAgent == userAgent {
		t.Fatal("桌面 UA 与默认移动 UA 不能相同")
	}
}
