package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// 源入口可达性巡检。
//
// 与 checkSource（「检测连接与播放」）的分工：后者跑完整链路（目录→分集→取流），
// 单源耗时数秒到数十秒，只能手动点；这里只探入口，几秒内能给全部源定性，
// 用来在 UI 上把死源标出来，避免用户点进去才发现用不了。
//
// 判定口径：连续失败达到 nativeReachFailureLimit 次才算不可用，
// 单次抖动不会让源消失；真实抓取失败也会计入，不需要额外请求。

const (
	nativeReachStateOK      = "ok"
	nativeReachStateBlocked = "blocked"
	nativeReachStateDown    = "down"
	nativeReachStateUnknown = "unknown"
)

const (
	nativeReachFailureLimit = 3
	nativeReachTTL          = 6 * time.Hour
	nativeReachTimeout      = 5 * time.Second
	nativeReachWorkers      = 6
	nativeReachFileName     = "source_health.json"
	nativeReachFileMaxBytes = 256 << 10
)

type nativeSourceReachability struct {
	Source     string    `json:"source"`
	State      string    `json:"state"`
	Failures   int       `json:"failures"`
	CheckedAt  time.Time `json:"checkedAt"`
	Host       string    `json:"host,omitempty"`
	HTTPStatus int       `json:"httpStatus,omitempty"`
	LatencyMS  int64     `json:"latencyMs,omitempty"`
	Message    string    `json:"message,omitempty"`
	Pinned     bool      `json:"pinned,omitempty"`
	Usable     bool      `json:"usable"`
}

type nativeProbeResult struct {
	record nativeSourceReachability
	ok     bool
}

type nativeReachabilityFile struct {
	Records map[string]nativeSourceReachability `json:"records"`
	SweptAt time.Time                           `json:"sweptAt"`
}

// sourceReachabilityLocked 读出某个源的巡检结论；引擎未初始化过也能安全调用。
func (engine *nativeEngine) sourceReachability(source string) nativeSourceReachability {
	source = canonicalProviderSource(source)
	engine.reachMu.Lock()
	defer engine.reachMu.Unlock()
	record, found := engine.reach[source]
	if !found {
		return nativeSourceReachability{Source: source, State: nativeReachStateUnknown, CheckedAt: time.Time{}}
	}
	return record
}

// sourceUsable 判断一个源当前是否值得在 UI 上正常展示。
// 红果是主源，永远保留；其余源连续失败达到阈值后判为不可用。
func (engine *nativeEngine) sourceUsable(source string) bool {
	source = canonicalProviderSource(source)
	if source == sourceHongguo || source == sourceCloudFront {
		return true
	}
	record := engine.sourceReachability(source)
	if record.State == nativeReachStateOK {
		return true
	}
	if record.Failures < nativeReachFailureLimit {
		return true
	}
	return false
}

// noteSourceOutcome 把真实抓取的结果计入巡检，成功即清零。
// 只有"源本身不可用"才该扣分，所以取消类错误不计。
func (engine *nativeEngine) noteSourceOutcome(source string, err error) {
	source = canonicalProviderSource(source)
	if source == "" {
		return
	}
	if err != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
		return
	}
	engine.reachMu.Lock()
	defer engine.reachMu.Unlock()
	if engine.reach == nil {
		engine.reach = map[string]nativeSourceReachability{}
	}
	previous := engine.reach[source]
	record := previous
	record.Source = source
	record.CheckedAt = time.Now()
	if err == nil {
		record.State = nativeReachStateOK
		record.Failures = 0
		record.Message = ""
		record.HTTPStatus = 0
		if previous.State == record.State && previous.Failures == 0 {
			return
		}
		engine.reach[source] = record
		engine.saveSourceReachabilityLocked()
		return
	}
	record.Failures++
	if record.Failures > 99 {
		record.Failures = 99
	}
	if record.State == nativeReachStateUnknown || record.State == "" {
		record.State = nativeReachStateDown
	}
	record.Message = truncate(publicError(err).Error(), 160)
	engine.reach[source] = record
	engine.saveSourceReachabilityLocked()
}

// noteDispatchOutcome 只挑能反映"源是否还在"的命令记分：
// 目录首页、详情、取流。翻页、搜索、下载进度等噪声不参与。
func (engine *nativeEngine) noteDispatchOutcome(input nativeInput, err error) {
	switch input.Action {
	case "catalog":
		if strings.TrimSpace(input.Query) != "" || max(1, input.Page) != 1 {
			return
		}
		engine.noteSourceOutcome(input.Source, err)
	case "detail", "resolve":
		engine.noteSourceOutcome(sourceFromDramaID(input.Drama.ID), err)
	}
}

// loadSourceReachability 从磁盘恢复上次巡检结论，首屏就能用，不必等探活。
func (engine *nativeEngine) loadSourceReachability() {
	engine.reach = map[string]nativeSourceReachability{}
	path := filepath.Join(engine.directory, nativeReachFileName)
	info, err := os.Stat(path)
	if err != nil || info.Size() > nativeReachFileMaxBytes {
		return
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var stored nativeReachabilityFile
	if json.Unmarshal(body, &stored) != nil {
		return
	}
	for source, record := range stored.Records {
		source = canonicalProviderSource(source)
		if source == "" || !nativeSourceAvailable(source) {
			continue
		}
		record.Source = source
		if record.State == "" {
			record.State = nativeReachStateUnknown
		}
		engine.reach[source] = record
	}
	if !stored.SweptAt.IsZero() {
		engine.reachAt = stored.SweptAt
	}
}

func (engine *nativeEngine) saveSourceReachabilityLocked() error {
	if engine.directory == "" {
		return nil
	}
	body, err := json.Marshal(nativeReachabilityFile{Records: engine.reach, SweptAt: engine.reachAt})
	if err != nil {
		return err
	}
	if len(body) > nativeReachFileMaxBytes {
		return errNativeSourceLimit
	}
	return writeNativeCacheFile(filepath.Join(engine.directory, nativeReachFileName), body)
}

// sourceReachabilitySnapshot 按"可用优先、再按名称"排序，供 UI 直接渲染。
func (engine *nativeEngine) sourceReachabilitySnapshot() []nativeSourceReachability {
	entries := nativeWebSourceEntries()
	items := make([]nativeSourceReachability, 0, len(entries))
	engine.reachMu.Lock()
	for _, entry := range entries {
		record, found := engine.reach[entry.id]
		if !found {
			record = nativeSourceReachability{Source: entry.id, State: nativeReachStateUnknown}
		}
		record.Source = entry.id
		record.Pinned = entry.pinned
		record.Usable = entry.pinned || record.State == nativeReachStateOK || record.Failures < nativeReachFailureLimit
		items = append(items, record)
	}
	engine.reachMu.Unlock()
	sort.SliceStable(items, func(left, right int) bool {
		if items[left].Usable != items[right].Usable {
			return items[left].Usable
		}
		if items[left].Failures != items[right].Failures {
			return items[left].Failures < items[right].Failures
		}
		return items[left].Source < items[right].Source
	})
	return items
}

// sourceHealthReport 是 UI 拉取巡检结论的入口。
// force 为真时同步跑一轮（用户手动「重新探测」）；否则只在过期时后台补一轮。
func (engine *nativeEngine) sourceHealthReport(ctx context.Context, force bool) map[string]any {
	engine.reachMu.Lock()
	busy := engine.reachBusy
	sweptAt := engine.reachAt
	engine.reachMu.Unlock()
	if force && !busy {
		engine.sweepSourceReachability(ctx)
	} else if !force && !busy && (sweptAt.IsZero() || time.Since(sweptAt) > nativeReachTTL) {
		goSafe("reachability.sweep", func() {
			sweepCtx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			engine.sweepSourceReachability(sweepCtx)
		})
		busy = true
	}
	engine.reachMu.Lock()
	sweptAt = engine.reachAt
	engine.reachMu.Unlock()
	return map[string]any{
		"items":      engine.sourceReachabilitySnapshot(),
		"refreshing": busy,
		"sweptAt":    sweptAt,
	}
}

// sweepSourceReachability 并发探一轮全部源。重复调用会直接返回，不排队。
func (engine *nativeEngine) sweepSourceReachability(ctx context.Context) {
	engine.reachMu.Lock()
	if engine.reachBusy {
		engine.reachMu.Unlock()
		return
	}
	engine.reachBusy = true
	engine.reachMu.Unlock()
	defer func() {
		engine.reachMu.Lock()
		engine.reachBusy = false
		engine.reachMu.Unlock()
	}()

	entries := nativeWebSourceEntries()
	results := make([]nativeSourceReachability, len(entries))
	semaphore := make(chan struct{}, nativeReachWorkers)
	var group sync.WaitGroup
	for index, entry := range entries {
		group.Add(1)
		go func(position int, id string) {
			defer group.Done()
			runSafely("reachability.probe", func() {
				semaphore <- struct{}{}
				defer func() { <-semaphore }()
				results[position] = engine.probeSourceEntry(ctx, id)
			})
		}(index, entry.id)
	}
	group.Wait()

	engine.reachMu.Lock()
	defer engine.reachMu.Unlock()
	if engine.reach == nil {
		engine.reach = map[string]nativeSourceReachability{}
	}
	for _, result := range results {
		if result.Source == "" || result.State == nativeReachStateUnknown {
			continue
		}
		previous := engine.reach[result.Source]
		if result.State == nativeReachStateOK {
			result.Failures = 0
		} else {
			result.Failures = previous.Failures + 1
			if result.Failures > 99 {
				result.Failures = 99
			}
		}
		engine.reach[result.Source] = result
	}
	engine.reachAt = time.Now()
	engine.saveSourceReachabilityLocked()
}

// nativeReachClient 专供入口探活：不跟随跳转、不复用下载连接池，
// 超时比 web 端的 4 秒略宽——部分站点首包就要 3 秒以上，太紧会误判。
var nativeReachClient = &http.Client{
	Timeout: 6 * time.Second,
	Transport: &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: 6 * time.Second,
		DisableKeepAlives:     true,
	},
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

// nativeReachProbeSkipped 列出根路径探活没有意义的源：
// 纯接口型（真实接口是 POST，打根路径必 404/超时）与主源。
func nativeReachProbeSkipped(source string) (string, bool) {
	switch canonicalProviderSource(source) {
	case sourceHongguo:
		return "主源，始终保留", true
	case sourceHuangdou, sourceHuangguoAI:
		return "接口型站源不做入口探活，按实际抓取结果判定", true
	}
	if spec, found := duanjuSourceSpecFor(source); found && spec.Kind == "api" {
		return "接口型站源不做入口探活，按实际抓取结果判定", true
	}
	return "", false
}

// probeSourceEntry 探一个源的全部入口地址，任一能通即算可用。
//
// 只对"根路径本身有意义"的站点探活，接口型源交给真实抓取与手动检测定性。
func (engine *nativeEngine) probeSourceEntry(ctx context.Context, source string) nativeSourceReachability {
	source = canonicalProviderSource(source)
	record := nativeSourceReachability{Source: source, State: nativeReachStateUnknown, CheckedAt: time.Now()}
	if message, skipped := nativeReachProbeSkipped(source); skipped {
		record.State = nativeReachStateOK
		record.Message = message
		return record
	}
	targets := engine.sourceProbeTargets(source)
	if len(targets) == 0 {
		record.State = nativeReachStateOK
		record.Message = "该源无需探活"
		return record
	}
	type probeResult = nativeProbeResult
	results := make(chan probeResult, len(targets))
	for _, target := range targets {
		go func(address string) {
			var result probeResult
			if runSafely("reachability.address", func() { result = probeSourceAddress(ctx, address) }) {
				result = probeResult{}
			}
			results <- result
		}(target)
	}
	var best *probeResult
	for range targets {
		result := <-results
		if result.ok {
			result.record.Source = source
			result.record.CheckedAt = time.Now()
			return result.record
		}
		if best == nil || result.record.HTTPStatus > best.record.HTTPStatus {
			copied := result
			best = &copied
		}
	}
	if best != nil {
		best.record.Source = source
		best.record.CheckedAt = time.Now()
		return best.record
	}
	record.State = nativeReachStateDown
	record.Message = "入口无响应"
	return record
}

// probeSourceAddress 单地址探活：不跟随跳转、只读开头，避免被大页面拖住。
func probeSourceAddress(ctx context.Context, address string) nativeProbeResult {
	var result nativeProbeResult
	result.record.CheckedAt = time.Now()
	target := strings.TrimRight(address, "/") + "/"
	if strings.Contains(address, "?") {
		// 带查询串的探测地址（采集接口）不能补斜杠，否则会改掉参数。
		target = address
	}
	started := time.Now()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		result.record.State = nativeReachStateDown
		result.record.Message = "入口地址无效"
		return result
	}
	request.Header.Set("User-Agent", userAgent)
	request.Header.Set("Range", "bytes=0-1023")
	response, err := nativeReachClient.Do(request)
	result.record.LatencyMS = time.Since(started).Milliseconds()
	if request.URL != nil {
		result.record.Host = request.URL.Hostname()
	}
	if err != nil {
		result.record.State = nativeReachStateDown
		result.record.Message = truncate(sourceProbeError(err), 120)
		return result
	}
	defer response.Body.Close()
	result.record.HTTPStatus = response.StatusCode
	switch {
	case response.StatusCode < 400:
		result.record.State = nativeReachStateOK
		result.ok = true
	case response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden ||
		response.StatusCode == http.StatusTooManyRequests:
		result.record.State = nativeReachStateBlocked
		result.record.Message = fmt.Sprintf("入口拦截（HTTP %d），需要浏览器验证", response.StatusCode)
	case response.StatusCode == http.StatusNotFound || response.StatusCode == http.StatusMethodNotAllowed ||
		response.StatusCode == http.StatusGone || response.StatusCode == http.StatusBadRequest:
		// 根路径没有内容不代表站点已死，接口型站源很常见，别据此扣分。
		result.record.State = nativeReachStateUnknown
		result.record.Message = fmt.Sprintf("根路径无内容（HTTP %d），需实际抓取确认", response.StatusCode)
	default:
		result.record.State = nativeReachStateDown
		result.record.Message = fmt.Sprintf("入口异常（HTTP %d）", response.StatusCode)
	}
	return result
}

// sourceProbeError 把底层网络错误压缩成一句人话，避免 UI 里出现整串 URL。
func sourceProbeError(err error) string {
	text := err.Error()
	var networkError net.Error
	if errors.As(err, &networkError) && networkError.Timeout() {
		return "入口连接超时"
	}
	lower := strings.ToLower(text)
	switch {
	case strings.Contains(lower, "no such host"):
		return "域名解析失败"
	case strings.Contains(lower, "connection refused"):
		return "入口拒绝连接"
	case strings.Contains(lower, "certificate"):
		return "证书校验失败"
	case strings.Contains(lower, "eof"):
		return "入口断开连接"
	}
	return "入口不可达：" + text
}
