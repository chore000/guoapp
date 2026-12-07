package core

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// resetHongguoMediaState 清空跨用例共享的“域名冷却 + 风控熔断”状态。
// 这两份状态都是包级变量（真实运行时本来就跨请求共享），用例之间必须显式复位。
func resetHongguoMediaState(t *testing.T) {
	t.Helper()
	reset := func() {
		hongguoHostPenaltyReset()
		hongguoRiskCircuit.mu.Lock()
		hongguoRiskCircuit.failures, hongguoRiskCircuit.blockedUntil = 0, time.Time{}
		hongguoRiskCircuit.mu.Unlock()
	}
	reset()
	t.Cleanup(reset)
}

// 同域空包后进入 45 秒冷却：冷却期内一次请求都不发，直接失败交给上层走公开线路。
func TestHongguoMediaHostCooldownSkipsRequests(t *testing.T) {
	resetHongguoMediaState(t)
	var calls atomic.Int32
	d := sourceFixtureDownloader(t, func(request *http.Request) (*http.Response, error) {
		calls.Add(1)
		return sourceFixtureResponse(request, http.StatusOK, ""), nil
	})
	d.rememberHongguoMediaDevice("3117036618305921", "3117036618310017")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if _, _, err := d.resolveHongguoSignedMediaBatch(ctx, []string{"7700158026468035646"}); err == nil {
		t.Fatal("空包应返回错误")
	}
	first := calls.Load()
	if first == 0 {
		t.Fatal("首轮应当发出请求")
	}
	// 每个候选域会多发一次「同域补发」，所以一轮上限是候选域数 + 1。
	if first > int32(hongguoMediaAttemptsPerRound)+1 {
		t.Fatalf("一轮最多 %d 个请求，实际 %d", hongguoMediaAttemptsPerRound+1, first)
	}

	// 冷却期内再点：一个请求都不该发。
	if _, _, err := d.resolveHongguoSignedMediaBatch(ctx, []string{"7700158026468035646"}); err == nil {
		t.Fatal("冷却期应返回错误")
	}
	if after := calls.Load(); after != first {
		t.Fatalf("冷却期不应再发请求：before=%d after=%d", first, after)
	}

	// 冷却到期后重新允许探测。
	hongguoHostPenalty.mu.Lock()
	for host, until := range hongguoHostPenalty.until {
		hongguoHostPenalty.until[host] = until.Add(-hongguoHostCooldown - time.Second)
	}
	hongguoHostPenalty.mu.Unlock()
	if _, _, err := d.resolveHongguoSignedMediaBatch(ctx, []string{"7700158026468035646"}); err == nil {
		t.Fatal("空包应返回错误")
	}
	if after := calls.Load(); after == first {
		t.Fatal("冷却到期后应重新探测")
	}
}

// 被跳过的这一轮不能当成新的空包证据累加熔断。
func TestHongguoMediaHostCooldownDoesNotTripCircuit(t *testing.T) {
	resetHongguoMediaState(t)
	d := sourceFixtureDownloader(t, func(request *http.Request) (*http.Response, error) {
		return sourceFixtureResponse(request, http.StatusOK, ""), nil
	})
	d.rememberHongguoMediaDevice("3117036618305921", "3117036618310017")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	_, _, _ = d.resolveHongguoSignedMediaBatch(ctx, []string{"7700158026468035646"})
	failures := d.hongguoMediaCircuitFailures()
	for attempt := 0; attempt < 3; attempt++ {
		_, _, err := d.resolveHongguoSignedMediaBatch(ctx, []string{"7700158026468035646"})
		if err == nil {
			t.Fatal("冷却期应返回错误")
		}
		if hongguoMediaFailureKind(err) != hongguoFailureHostsCooling {
			t.Fatalf("冷却期应归类为 hosts_cooling，实际 %v", err)
		}
	}
	if d.hongguoMediaCircuitFailures() != failures {
		t.Fatalf("被跳过的请求不应累加熔断计数：before=%d after=%d", failures, d.hongguoMediaCircuitFailures())
	}
}

// 冷启动偶发空包：同域补发一次命中后应正常返回，且这条线路不该被冷却。
func TestHongguoMediaEmptyRetriesSameHost(t *testing.T) {
	resetHongguoMediaState(t)
	transport := &hongguoEmptyFirstTransport{}
	d := hongguoBatchDownloader(transport)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	items, _, err := d.resolveHongguoSignedMediaBatch(ctx, []string{"7700158026468035646"})
	if err != nil {
		t.Fatalf("补发应能拿到播放信息，实际: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("应返回 1 集播放信息，实际 %d", len(items))
	}
	if calls := transport.callCount(); calls != 2 {
		t.Fatalf("应正好补发一次（共 2 个请求），实际 %d", calls)
	}
	if hosts := transport.hostCount(); hosts != 1 {
		t.Fatalf("补发必须留在同一个域，实际用了 %d 个域", hosts)
	}
	host := d.hongguoMediaHostOrder()[0]
	if hongguoHostCooling(host) {
		t.Fatal("补发成功说明线路可用，不应进入冷却")
	}
	if failures := d.hongguoMediaCircuitFailures(); failures != 0 {
		t.Fatalf("补发成功后不应累计空包，实际 %d", failures)
	}
}

// hongguoEmptyFirstTransport 第一次返回空包，之后返回正常播放模型。
type hongguoEmptyFirstTransport struct {
	mu    sync.Mutex
	calls int
	hosts map[string]bool
}

func (transport *hongguoEmptyFirstTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	body, _ := io.ReadAll(request.Body)
	var payload struct {
		Mixed map[string][]string `json:"mixed_video_id_map"`
	}
	_ = json.Unmarshal(body, &payload)
	transport.mu.Lock()
	transport.calls++
	first := transport.calls == 1
	if transport.hosts == nil {
		transport.hosts = map[string]bool{}
	}
	transport.hosts[request.URL.Host] = true
	transport.mu.Unlock()
	text := ""
	if !first {
		text = hongguoBatchResponse(payload.Mixed["1004"], time.Now().Add(10*time.Minute).Unix())
	}
	return &http.Response{
		StatusCode:    http.StatusOK,
		Header:        http.Header{"Content-Type": []string{"application/json"}},
		Body:          io.NopCloser(strings.NewReader(text)),
		ContentLength: int64(len(text)),
		Request:       request,
	}, nil
}

func (transport *hongguoEmptyFirstTransport) callCount() int {
	transport.mu.Lock()
	defer transport.mu.Unlock()
	return transport.calls
}

func (transport *hongguoEmptyFirstTransport) hostCount() int {
	transport.mu.Lock()
	defer transport.mu.Unlock()
	return len(transport.hosts)
}
