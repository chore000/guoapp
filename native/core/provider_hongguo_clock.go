package core

import (
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

// 签名时间校准。
//
// x-khronos、x-ss-req-ticket 以及 gorgon / medusa 内嵌的 khronos 全部来自本机时钟；
// 本机时钟漂移几十秒会让整批签名被判过期，表现为 HTTP 200 + 空包
// （《短剧之家》3.1.37 的修复方式：按服务器 HTTP Date 校准，红果域名优先）。
// 校准值只在偏差超过 Date 头的秒级精度（5 秒）时才写入，
// 且限制在 ±10 分钟内，防止错误 Date 头把时钟带偏。
var hongguoClockOffset atomic.Int64

// hongguoAbsorbServerDate 用一次签名请求响应里的 Date 头校准时钟。
func hongguoAbsorbServerDate(header http.Header) {
	raw := strings.TrimSpace(header.Get("Date"))
	if raw == "" {
		return
	}
	server, err := time.Parse(http.TimeFormat, raw)
	if err != nil || server.IsZero() {
		return
	}
	offset := time.Until(server)
	if offset >= -hongguoClockTolerance && offset <= hongguoClockTolerance {
		return
	}
	if offset < -hongguoClockTrustLimit || offset > hongguoClockTrustLimit {
		return
	}
	hongguoClockOffset.Store(int64(offset))
}

// hongguoNow 返回校准后的当前时间，供签名时间（khronos / ticket）统一使用。
func hongguoNow() time.Time {
	return time.Now().Add(time.Duration(hongguoClockOffset.Load()))
}

// hongguoClockTolerance 是 Date 头秒级精度加 RTT 抖动留出的容差。
const hongguoClockTolerance = 5 * time.Second

// hongguoClockTrustLimit 是可采信的最大偏差；超过说明 Date 头不可信。
const hongguoClockTrustLimit = 10 * time.Minute
