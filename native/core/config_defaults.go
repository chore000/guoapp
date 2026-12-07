package core

import "strings"

const (
	defaultAPIBase   = "https://dr6skssi3nxbk.cloudfront.net"
	defaultCDNURL    = "https://sjljsla.lkkwip.cn"
	userAgent        = "Mozilla/5.0 (iPhone; CPU iPhone OS 18_7 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/26.6 Mobile/15E148 Safari/604.1"
	xUserAgent       = "BuildID=com.abc.Butterfly;SysType=ios;DevID=00000000000000000000000000000;Ver=1.0.0;DevType=iPhone;DeviceBrand=APPLE;DeviceModel=iPhone;SystemName=iOS;SystemVersion=18.7;Terminal=1;IsH5=1;Sid=00000000000000000000000000000000"
	desktopUserAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/150.0.0.0 Safari/537.36"
)

func hostNeedsDesktopUserAgent(host string) bool {
	switch strings.ToLower(host) {
	case "hongguoduanju.com", "www.hongguoduanju.com":
		return true
	}
	return false
}
