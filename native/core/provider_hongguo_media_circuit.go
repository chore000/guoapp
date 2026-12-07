package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// 红果取流熔断。
//
// 取流接口（video_model / multi_video_model）对不信任的请求返回「HTTP 200 + 0 字节」，
// 这是网关侧的判定，不是单集问题：实测换域名、换设备身份、换请求体形状、换 UA/版本、
// 甚至去掉 X-Argus / X-Ladon / X-Medusa 都得到同样的空包，而同一套签名打详情接口正常。
// 按集反复重试既拿不到数据，又会把风控分继续拉高，并把每集取流拖到十几秒。
//
// 因此这里做一次全局熔断：连续若干次空包就整体断开取流通道，冷却期内一次请求都不发，
// 直接让上层走公开 360p 兜底；冷却结束先放一次探测，成功即恢复。
const (
	hongguoMediaCircuitFile  = "hongguo-media-circuit.json"
	hongguoMediaCircuitLimit = 2
)

// hongguoMediaCircuitDecay：距上次熔断超过这个间隔，把「连续熔断次数」重置。
// 客户端可能隔好几天才开一次，跨天旧账不该继续把冷却档位往上顶
// （11-24 两次 + 11-30 一次，实际跨度 6 天，却按「连续第 3 次」锁了 2 小时）。
const hongguoMediaCircuitDecay = 12 * time.Hour

// hongguoMediaCircuitRetryWindow：熔断期内每隔这么久放一次单发探测。
// 网关空包常是几分钟级的瞬时限流，死等 2–6 小时只会让用户以为「被永久封了」；
// 探测本身走单发 + 同域补发，量很小，失败按阶梯档位重新熔断。
const hongguoMediaCircuitRetryWindow = 20 * time.Minute

// hongguoMediaCircuitEmptyDecay：两次空包间隔超过这么久就当作互不相关的偶发，
// 不累计到熔断阈值。实测冷启动首单空包一天可能碰到好几次（12-01 20:47 又一次，
// 1 分钟后单发即 1080P），把它们攒成「连续空包」只会凭空熔断。
const hongguoMediaCircuitEmptyDecay = 10 * time.Minute

// hongguoMediaCircuitCooldownFor 指数退避：实测红果风控窗口常超过 20 分钟，
// 冷却一到就探测、探测又空包，会形成「刚恢复又熔断」的循环（11-11 三次熔断间隔仅 23/38 分钟）。
// 因此按连续熔断次数逐级拉长：20 分钟 → 1 小时 → 2 小时 → 6 小时，给通道留足冷却时间。
func hongguoMediaCircuitCooldownFor(trips int) time.Duration {
	switch {
	case trips <= 1:
		return 20 * time.Minute
	case trips == 2:
		return time.Hour
	case trips == 3:
		return 2 * time.Hour
	default:
		return 6 * time.Hour
	}
}

// errHongguoMediaCircuitOpen 表示取流通道处于熔断期，调用方应直接走兜底。
var errHongguoMediaCircuitOpen = errors.New("红果取流通道处于熔断期，已直接使用公开线路")

type hongguoMediaCircuitState struct {
	Failures     int       `json:"failures"`
	Trips        int       `json:"trips,omitempty"`
	Probe        bool      `json:"probe,omitempty"`
	EarlyProbe   bool      `json:"earlyProbe,omitempty"`
	LastTripAt   time.Time `json:"lastTripAt,omitempty"`
	LastProbeAt  time.Time `json:"lastProbeAt,omitempty"`
	LastEmptyAt  time.Time `json:"lastEmptyAt,omitempty"`
	BlockedUntil time.Time `json:"blockedUntil"`
	Reason       string    `json:"reason,omitempty"`
	UpdatedAt    time.Time `json:"updatedAt"`
}

var hongguoMediaCircuit struct {
	mu     sync.Mutex
	loaded bool
	dir    string
	state  hongguoMediaCircuitState
}

func (downloader *Downloader) hongguoMediaCircuitPath() string {
	if downloader.cfg.dataDir == "" {
		return ""
	}
	return filepath.Join(downloader.cfg.dataDir, hongguoMediaCircuitFile)
}

// hongguoMediaCircuitEnsure 按数据目录懒加载落盘状态；目录变化（测试、多账号）时重新载入。
func (downloader *Downloader) hongguoMediaCircuitEnsure() {
	dir := downloader.cfg.dataDir
	if hongguoMediaCircuit.loaded && hongguoMediaCircuit.dir == dir {
		return
	}
	hongguoMediaCircuit.loaded = true
	hongguoMediaCircuit.dir = dir
	hongguoMediaCircuit.state = hongguoMediaCircuitState{}
	path := downloader.hongguoMediaCircuitPath()
	if path == "" {
		return
	}
	content, err := os.ReadFile(path)
	if err != nil || len(content) == 0 {
		return
	}
	var state hongguoMediaCircuitState
	if json.Unmarshal(content, &state) == nil {
		hongguoMediaCircuit.state = state
	}
}

func (downloader *Downloader) hongguoMediaCircuitPersist() {
	path := downloader.hongguoMediaCircuitPath()
	if path == "" {
		return
	}
	hongguoMediaCircuit.state.UpdatedAt = time.Now()
	encoded, err := json.Marshal(hongguoMediaCircuit.state)
	if err != nil {
		return
	}
	_ = os.WriteFile(path, encoded, 0o600)
}

// hongguoMediaCircuitOpen 报告取流通道是否处于熔断期——纯查询，无副作用。
//
// 这里绝不能顺手"领取"探测机会：历史上本函数会在判断阶段就把 Probe/LastProbeAt
// 落盘，但真正的请求在 resolveHongguoSignedMediaBatchTyped 后半段才发。中间只要
// 因为域名冷却、ctx 取消、身份不可用等提前返回，探测机会就被白费，且 LastProbeAt
// 已刷新成当下——接下来整整一个重试窗口都不会再放行，熔断就此卡死（12-03 现场：
// 服务端探针 1080P，客户端却一直短路到 360p 退避）。探测领取改由 claimProbe 在
// 真正发请求前一步完成，两者严格成对。
func (downloader *Downloader) hongguoMediaCircuitOpen() bool {
	hongguoMediaCircuit.mu.Lock()
	defer hongguoMediaCircuit.mu.Unlock()
	downloader.hongguoMediaCircuitEnsure()
	state := hongguoMediaCircuit.state
	if state.BlockedUntil.IsZero() {
		return false
	}
	if time.Now().Before(state.BlockedUntil) {
		// 熔断期不是死锁：距上次探测超过重试窗口就放行一次单发探测。
		return time.Since(state.LastProbeAt) < hongguoMediaCircuitRetryWindow
	}
	// 冷却到期：放行探测，但不在查询里改状态。
	return false
}

// hongguoMediaCircuitProbeDue 纯查询：当前是否到了该放一次探测的点。
// 供取流主路径在构造请求前决定"只打一个域名"，不改变任何状态。
func (downloader *Downloader) hongguoMediaCircuitProbeDue() bool {
	hongguoMediaCircuit.mu.Lock()
	defer hongguoMediaCircuit.mu.Unlock()
	downloader.hongguoMediaCircuitEnsure()
	state := hongguoMediaCircuit.state
	if state.BlockedUntil.IsZero() {
		return false
	}
	if time.Now().Before(state.BlockedUntil) {
		return time.Since(state.LastProbeAt) >= hongguoMediaCircuitRetryWindow
	}
	return true // 冷却到期，下一次是首次探测
}

// hongguoMediaCircuitClaimProbe 在即将发出取流请求前领取探测机会。
// 必须在"已经确认有可用域名、身份、ctx 正常"之后调用，确保每次领取都对应一次真实请求。
// 返回 true 表示本次是探测请求（只发一个、失败立即重新熔断）。
func (downloader *Downloader) hongguoMediaCircuitClaimProbe() bool {
	hongguoMediaCircuit.mu.Lock()
	defer hongguoMediaCircuit.mu.Unlock()
	downloader.hongguoMediaCircuitEnsure()
	state := &hongguoMediaCircuit.state
	if state.BlockedUntil.IsZero() {
		// 非熔断状态：清理上一轮探测可能残留的标记，正常批量取流。
		state.Probe = false
		state.EarlyProbe = false
		return false
	}
	now := time.Now()
	if now.Before(state.BlockedUntil) {
		// 熔断期内的提前探测：距上次探测必须够久，避免连发消耗风控额度。
		if now.Sub(state.LastProbeAt) < hongguoMediaCircuitRetryWindow {
			return false
		}
		state.Failures = 0
		state.Probe = true
		state.EarlyProbe = true
	} else {
		// 冷却首次结束的探测：解除阻断，单发验证通道是否恢复。
		state.BlockedUntil = time.Time{}
		state.Failures = 0
		state.Probe = true
		state.EarlyProbe = false
	}
	state.LastProbeAt = now
	downloader.hongguoMediaCircuitPersist()
	return true
}

// hongguoMediaCircuitProbing 报告当前是否处于探测阶段（冷却结束后的首次探测，
// 或熔断期内到点放行的那一次）。此时只允许发一个请求，
// 成功即恢复；普通探测失败进入下一档冷却，提前探测失败只维持原期限。
func (downloader *Downloader) hongguoMediaCircuitProbing() bool {
	hongguoMediaCircuit.mu.Lock()
	defer hongguoMediaCircuit.mu.Unlock()
	downloader.hongguoMediaCircuitEnsure()
	return hongguoMediaCircuit.state.Probe
}

// hongguoMediaCircuitRemaining 返回剩余熔断时间，便于在错误信息与诊断里说明。
func (downloader *Downloader) hongguoMediaCircuitRemaining() time.Duration {
	hongguoMediaCircuit.mu.Lock()
	defer hongguoMediaCircuit.mu.Unlock()
	downloader.hongguoMediaCircuitEnsure()
	if hongguoMediaCircuit.state.BlockedUntil.IsZero() {
		return 0
	}
	if remaining := time.Until(hongguoMediaCircuit.state.BlockedUntil); remaining > 0 {
		return remaining
	}
	return 0
}

// hongguoMediaCircuitFailures 返回当前连续空包次数，供「是否继续探测备用线路」判断。
func (downloader *Downloader) hongguoMediaCircuitFailures() int {
	hongguoMediaCircuit.mu.Lock()
	defer hongguoMediaCircuit.mu.Unlock()
	downloader.hongguoMediaCircuitEnsure()
	return hongguoMediaCircuit.state.Failures
}

// hongguoMediaCircuitTrips 返回当前「连续熔断次数」，用于诊断与档位判断。
func (downloader *Downloader) hongguoMediaCircuitTrips() int {
	hongguoMediaCircuit.mu.Lock()
	defer hongguoMediaCircuit.mu.Unlock()
	downloader.hongguoMediaCircuitEnsure()
	return hongguoMediaCircuit.state.Trips
}

// hongguoMediaCircuitSucceed 取流成功后清空计数并解除熔断。
func (downloader *Downloader) hongguoMediaCircuitSucceed() {
	hongguoMediaCircuit.mu.Lock()
	defer hongguoMediaCircuit.mu.Unlock()
	downloader.hongguoMediaCircuitEnsure()
	if hongguoMediaCircuit.state.Failures == 0 && hongguoMediaCircuit.state.BlockedUntil.IsZero() {
		return
	}
	hongguoMediaCircuit.state = hongguoMediaCircuitState{}
	downloader.hongguoMediaCircuitPersist()
}

// hongguoMediaCircuitFail 记录一次整批取流失败；空包累计到阈值即整条通道熔断。
// 非空包错误（超时、断网）只计数不熔断，避免把临时网络问题误判成风控。
func (downloader *Downloader) hongguoMediaCircuitFail(err error) {
	if err == nil {
		downloader.hongguoMediaCircuitSucceed()
		return
	}
	if !errors.Is(err, errHongguoEmptyBody) {
		return
	}
	hongguoMediaCircuit.mu.Lock()
	defer hongguoMediaCircuit.mu.Unlock()
	downloader.hongguoMediaCircuitEnsure()
	// 熔断期内的提前探测仍空包：维持原冷却期限，既不升级档位也不追加请求。
	if hongguoMediaCircuit.state.EarlyProbe && time.Now().Before(hongguoMediaCircuit.state.BlockedUntil) {
		hongguoMediaCircuit.state.Failures = 0
		hongguoMediaCircuit.state.Probe = true
		hongguoMediaCircuit.state.EarlyProbe = false
		hongguoMediaCircuit.state.LastProbeAt = time.Now()
		downloader.hongguoMediaCircuitPersist()
		downloader.recordDiagnostic(diagnosticEvent{
			Event:   "hongguo_media_circuit",
			Message: "红果取流提前探测仍返回空包，维持原冷却，不升级档位",
		})
		return
	}
	// 跨天旧账不计入「连续」：距上次熔断超过衰减窗口就从头算档位。
	if !hongguoMediaCircuit.state.LastTripAt.IsZero() && time.Since(hongguoMediaCircuit.state.LastTripAt) >= hongguoMediaCircuitDecay {
		hongguoMediaCircuit.state.Trips = 0
	}
	// 间隔很久的两次空包是各自独立的偶发，不往熔断阈值上累计。
	if !hongguoMediaCircuit.state.LastEmptyAt.IsZero() && time.Since(hongguoMediaCircuit.state.LastEmptyAt) >= hongguoMediaCircuitEmptyDecay {
		hongguoMediaCircuit.state.Failures = 0
	}
	hongguoMediaCircuit.state.LastEmptyAt = time.Now()
	// 探测阶段失败一次就判定风控仍在，立即重新熔断，不再累计到阈值。
	limit := hongguoMediaCircuitLimit
	if hongguoMediaCircuit.state.Probe {
		limit = 1
	}
	hongguoMediaCircuit.state.Failures++
	if hongguoMediaCircuit.state.Failures < limit {
		downloader.hongguoMediaCircuitPersist()
		return
	}
	now := time.Now()
	hongguoMediaCircuit.state.Failures = 0
	hongguoMediaCircuit.state.Probe = false
	hongguoMediaCircuit.state.EarlyProbe = false
	hongguoMediaCircuit.state.Trips++
	hongguoMediaCircuit.state.LastTripAt = now
	hongguoMediaCircuit.state.LastProbeAt = now
	cooldown := hongguoMediaCircuitCooldownFor(hongguoMediaCircuit.state.Trips)
	hongguoMediaCircuit.state.BlockedUntil = now.Add(cooldown)
	hongguoMediaCircuit.state.Reason = "取流接口连续返回空包（网关风控）"
	downloader.hongguoMediaCircuitPersist()
	downloader.recordDiagnostic(diagnosticEvent{
		Event:   "hongguo_media_circuit",
		Message: fmt.Sprintf("红果取流通道熔断 %s（连续第 %d 次），期间直接使用公开 360p 线路", cooldown, hongguoMediaCircuit.state.Trips),
	})
}

// hongguoMediaCircuitTripNow 立即熔断：用于「换过身份仍然空包」这类已经确证的全局拦截。
func (downloader *Downloader) hongguoMediaCircuitTripNow() {
	hongguoMediaCircuit.mu.Lock()
	downloader.hongguoMediaCircuitEnsure()
	if !hongguoMediaCircuit.state.LastTripAt.IsZero() && time.Since(hongguoMediaCircuit.state.LastTripAt) >= hongguoMediaCircuitDecay {
		hongguoMediaCircuit.state.Trips = 0
	}
	now := time.Now()
	hongguoMediaCircuit.state.Failures = 0
	hongguoMediaCircuit.state.Probe = false
	hongguoMediaCircuit.state.EarlyProbe = false
	hongguoMediaCircuit.state.Trips++
	hongguoMediaCircuit.state.LastTripAt = now
	hongguoMediaCircuit.state.LastProbeAt = now
	cooldown := hongguoMediaCircuitCooldownFor(hongguoMediaCircuit.state.Trips)
	hongguoMediaCircuit.state.BlockedUntil = now.Add(cooldown)
	hongguoMediaCircuit.state.Reason = "换过设备身份仍返回空包，判定为通道级拦截"
	downloader.hongguoMediaCircuitPersist()
	hongguoMediaCircuit.mu.Unlock()
	downloader.recordDiagnostic(diagnosticEvent{
		Event:   "hongguo_media_circuit",
		Message: fmt.Sprintf("红果取流通道熔断 %s（连续第 %d 次），期间直接使用公开 360p 线路", cooldown, hongguoMediaCircuit.state.Trips),
	})
}

// hongguoMediaDegradedNote 供状态展示：熔断期内说明为什么红果只能拿到 360p。
func (downloader *Downloader) hongguoMediaDegradedNote() string {
	remaining := downloader.hongguoMediaCircuitRemaining()
	if remaining <= 0 {
		return ""
	}
	return fmt.Sprintf("红果高清线路被网关限制，当前用公开 360p 播放，约 %s 后自动重试", shortHongguoRemaining(remaining))
}
