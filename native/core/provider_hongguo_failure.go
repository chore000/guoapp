package core

import (
	"errors"
	"fmt"
	"time"
)

// 红果取流失败分五类，提示必须让用户一眼分清「限流 / 冷却 / 空包 / 编码 / 其他」。
// 之前把几种原因拼成一句「网关拦截」，看起来像被封号，实际大多数只是瞬时限制。
const (
	hongguoFailureIdentity     = "identity_rate_limited"
	hongguoFailureCircuit      = "circuit_open"
	hongguoFailureHostsCooling = "hosts_cooling"
	hongguoFailureEmptyBody    = "empty_body"
	hongguoFailureCodec        = "codec_unsupported"
	hongguoFailureUnknown      = "unknown"
)

// errHongguoHostsCooling 表示所有取流域名刚返回过空包，正处于冷却期：
// 这一轮一个请求都没发，因此不能当成新的空包证据累加熔断。
var errHongguoHostsCooling = errors.New("取流域名正在冷却")

// hongguoMediaFailureKind 归类失败原因，供日志与提示复用。
func hongguoMediaFailureKind(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, errHongguoIdentityUnavailable):
		return hongguoFailureIdentity
	case errors.Is(err, errHongguoMediaCircuitOpen):
		return hongguoFailureCircuit
	case errors.Is(err, errHongguoHostsCooling):
		return hongguoFailureHostsCooling
	case errors.Is(err, errHongguoEmptyBody):
		return hongguoFailureEmptyBody
	case errors.Is(err, errHongguoCodecUnsupported):
		return hongguoFailureCodec
	default:
		return hongguoFailureUnknown
	}
}

// hongguoMediaFailureMessage 生成面向用户的单句结论。
func (d *Downloader) hongguoMediaFailureMessage(err error) string {
	switch hongguoMediaFailureKind(err) {
	case hongguoFailureIdentity:
		return "红果设备注册触发限流（15 分钟内最多 2 次），请稍后再试"
	case hongguoFailureCircuit:
		if remaining := d.hongguoMediaCircuitRemaining(); remaining > 0 {
			return fmt.Sprintf("红果高清线路暂不可用（网关限制），已用 360p 播放，约 %s 后自动重试", shortHongguoRemaining(remaining))
		}
		return "红果高清线路暂不可用（网关限制），已用 360p 播放"
	case hongguoFailureHostsCooling:
		if remaining := hongguoHostCooldownRemaining(); remaining > 0 {
			return fmt.Sprintf("取流域名刚返回空包，正在冷却（约剩 %s），已跳过本次请求", remaining.Round(time.Second))
		}
		return "取流域名刚返回空包，正在冷却，已跳过本次请求"
	case hongguoFailureEmptyBody:
		return "红果取流接口空包：多为瞬时限流，或该集本来就没有 App 线路"
	case hongguoFailureCodec:
		return "该集仅提供 H.266（bytevc2）编码，当前播放内核不支持"
	default:
		return "红果取流失败"
	}
}

// shortHongguoRemaining 把剩余冷却折算成「下次自动重试」的等待时间：
// 熔断期内每 hongguoMediaCircuitRetryWindow 会放一次探测，所以不必报满 2–6 小时。
func shortHongguoRemaining(remaining time.Duration) string {
	if remaining > hongguoMediaCircuitRetryWindow {
		remaining = hongguoMediaCircuitRetryWindow
	}
	minutes := int((remaining + time.Minute - 1) / time.Minute)
	if minutes < 1 {
		minutes = 1
	}
	return fmt.Sprintf("%d 分钟", minutes)
}

// hongguoDescribeFailure 拼接「结论 + 原始错误」，保留错误链给上层判定。
func (d *Downloader) hongguoDescribeFailure(err error) error {
	if err == nil {
		return nil
	}
	message := d.hongguoMediaFailureMessage(err)
	kind := hongguoMediaFailureKind(err)
	if message == err.Error() {
		return err
	}
	return fmt.Errorf("%s（%s）：%w", message, kind, err)
}
