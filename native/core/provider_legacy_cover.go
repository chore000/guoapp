package core

import (
	"net/url"
	"strings"
)

func legacyCoverURL(value any) string {
	address := strings.TrimSpace(coverPathFromAny(value))
	if address == "" {
		return ""
	}
	if strings.HasPrefix(address, "//") {
		address = "https:" + address
	}
	parsed, err := url.Parse(address)
	if err != nil || parsed.User != nil {
		return ""
	}
	if parsed.IsAbs() {
		if validNativeCoverURL(parsed) {
			return address
		}
		return ""
	}
	if strings.Contains(address, "..") || strings.Contains(address, "://") {
		return ""
	}
	address = strings.TrimLeft(address, "/")
	if strings.HasPrefix(address, "upload/") || strings.HasPrefix(address, "upload_01/") {
		return "https://pic.zdmhyg.cn/" + address
	}
	return "https://zzzznnn.lkkwip.cn/" + address
}

func repairLegacyCoverURL(drama nativeDrama) string {
	if sourceFromDramaID(drama.ID) != sourceCloudFront && drama.Source != sourceCloudFront {
		return drama.Cover
	}
	address, err := url.Parse(drama.Cover)
	media, _ := url.Parse(defaultCDNURL)
	if err == nil && strings.EqualFold(address.Hostname(), media.Hostname()) {
		address.Scheme, address.Host = "", ""
		return legacyCoverURL(address.String())
	}
	return legacyCoverURL(drama.Cover)
}

// 红果部分分类（AI 短剧）下发的封面用的是签名域名 *-sign.fqnovelpic.com，
// 该域名对匿名请求一律返回 403；而同一份图片在 novel.byteimg.com 上是公开的，
// 换掉主机名就能正常取到（路径和 ~tplv 参数保持不变）。
func normalizeCoverHost(address string) string {
	parsed, err := url.Parse(address)
	if err != nil || parsed.Host == "" {
		return address
	}
	if !strings.Contains(strings.ToLower(parsed.Hostname()), "fqnovelpic.com") {
		return address
	}
	parsed.Host = "p6-novel.byteimg.com"
	// 签名只对原域名有效，且带签名时 CDN 会直接返回 HEIC 原图（Windows 解不了）；
	// 公开域名不认这个签名，去掉 query 后 CDN 会按后缀转成 JPEG。
	parsed.RawQuery = ""
	return parsed.String()
}
