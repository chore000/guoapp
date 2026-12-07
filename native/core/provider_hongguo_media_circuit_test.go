package core

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestHongguoMediaCircuitTripsAfterRepeatedEmptyBody(t *testing.T) {
	d := &Downloader{cfg: Config{dataDir: t.TempDir()}, providerHosts: map[string]string{}}
	if d.hongguoMediaCircuitOpen() {
		t.Fatal("circuit should start closed")
	}
	d.hongguoMediaCircuitFail(errHongguoEmptyBody)
	if d.hongguoMediaCircuitOpen() {
		t.Fatal("a single empty batch should not trip the circuit yet")
	}
	d.hongguoMediaCircuitFail(errHongguoEmptyBody)
	if !d.hongguoMediaCircuitOpen() {
		t.Fatal("circuit should trip after the failure limit")
	}
	if d.hongguoMediaCircuitRemaining() <= 0 {
		t.Fatal("remaining cooldown should be positive while open")
	}
	if note := d.hongguoMediaDegradedNote(); note == "" {
		t.Fatal("degraded note should describe the 360p fallback")
	}
}

func TestHongguoMediaCircuitPersistsAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	first := &Downloader{cfg: Config{dataDir: dir}, providerHosts: map[string]string{}}
	first.hongguoMediaCircuitFail(errHongguoEmptyBody)
	first.hongguoMediaCircuitFail(errHongguoEmptyBody)
	if !first.hongguoMediaCircuitOpen() {
		t.Fatal("first instance should be open")
	}
	// 重启后不能重新开始狂打接口。
	restarted := &Downloader{cfg: Config{dataDir: dir}, providerHosts: map[string]string{}}
	if !restarted.hongguoMediaCircuitOpen() {
		t.Fatal("circuit state was not restored from disk")
	}
	// 冷却到期后应恢复探测。
	hongguoMediaCircuit.mu.Lock()
	hongguoMediaCircuit.state.BlockedUntil = time.Now().Add(-time.Second)
	hongguoMediaCircuit.mu.Unlock()
	if restarted.hongguoMediaCircuitOpen() {
		t.Fatal("circuit should reopen for probing after cooldown")
	}
}

func TestHongguoMediaCircuitIgnoresTransientErrors(t *testing.T) {
	d := &Downloader{cfg: Config{dataDir: t.TempDir()}, providerHosts: map[string]string{}}
	for index := 0; index < 5; index++ {
		d.hongguoMediaCircuitFail(errors.New("i/o timeout"))
	}
	if d.hongguoMediaCircuitOpen() {
		t.Fatal("network errors must not be treated as gateway risk control")
	}
}

func TestHongguoMediaCircuitSuccessResets(t *testing.T) {
	d := &Downloader{cfg: Config{dataDir: t.TempDir()}, providerHosts: map[string]string{}}
	d.hongguoMediaCircuitFail(errHongguoEmptyBody)
	d.hongguoMediaCircuitSucceed()
	if d.hongguoMediaCircuitFailures() != 0 || d.hongguoMediaCircuitOpen() {
		t.Fatal("success should clear the accumulated failures")
	}
}

// 熔断期内必须一个请求都不发：这是「深层解决」的关键——不再按集空转。
func TestHongguoMediaCircuitSendsNoRequestsWhileOpen(t *testing.T) {
	resetHongguoMediaState(t)
	var calls atomic.Int32
	d := sourceFixtureDownloader(t, func(request *http.Request) (*http.Response, error) {
		calls.Add(1)
		return sourceFixtureResponse(request, http.StatusOK, ""), nil
	})
	// 用已注册身份取流：本地随机身份会稳定空包，不再作为兜底。
	d.rememberHongguoMediaDevice("3117036618305921", "3117036618310017")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// 前两批把熔断打开（每批至少一次请求）。
	for attempt := 0; attempt < 2; attempt++ {
		// 域名冷却由另一份状态维护，这里清掉才能让第二批真的发出请求、积累证据。
		hongguoHostPenaltyReset()
		if _, _, err := d.resolveHongguoSignedMediaBatch(ctx, []string{"7700158026468035646"}); err == nil {
			t.Fatalf("attempt %d should fail, got nil", attempt)
		}
	}
	if !d.hongguoMediaCircuitOpen() {
		t.Fatal("circuit should be open after two empty batches")
	}
	before := calls.Load()
	if before == 0 {
		t.Fatal("expected requests before the circuit opened")
	}
	// 熔断后连续三次取流都不应有任何网络请求。
	for attempt := 0; attempt < 3; attempt++ {
		_, _, err := d.resolveHongguoSignedMediaBatch(ctx, []string{"7699408246758460478"})
		if !errors.Is(err, errHongguoMediaCircuitOpen) {
			t.Fatalf("attempt %d should short-circuit, got %v", attempt, err)
		}
	}
	if after := calls.Load(); after != before {
		t.Fatalf("circuit open must not send requests: before=%d after=%d", before, after)
	}
}

func TestHongguoMediaCircuitCooldownEscalates(t *testing.T) {
	resetHongguoMediaState(t)
	downloader := &Downloader{cfg: Config{dataDir: t.TempDir()}}
	expected := []time.Duration{20 * time.Minute, time.Hour, 2 * time.Hour, 6 * time.Hour}
	for index, want := range expected {
		downloader.hongguoMediaCircuitTripNow()
		remaining := downloader.hongguoMediaCircuitRemaining()
		if remaining > want+5*time.Second || remaining < want-5*time.Second {
			t.Fatalf("trip %d cooldown = %s, want ~%s", index+1, remaining.Round(time.Second), want)
		}
	}
	if trips := hongguoMediaCircuit.state.Trips; trips != len(expected) {
		t.Fatalf("trip counter = %d, want %d", trips, len(expected))
	}
	downloader.hongguoMediaCircuitSucceed()
	if trips := hongguoMediaCircuit.state.Trips; trips != 0 || downloader.hongguoMediaCircuitOpen() {
		t.Fatalf("success must clear trips and reopen the channel: trips=%d open=%v", trips, downloader.hongguoMediaCircuitOpen())
	}
}

func TestHongguoIdentityLabel(t *testing.T) {
	dir := t.TempDir()
	payload := `{"deviceId":"3731082099830167","installId":"2451291466930698"}`
	if err := os.WriteFile(filepath.Join(dir, hongguoDeviceOverrideFile), []byte(payload), 0o600); err != nil {
		t.Fatal(err)
	}
	d := &Downloader{cfg: Config{dataDir: dir}, providerHosts: map[string]string{}}
	if got := d.hongguoIdentityLabel("3731082099830167", "2451291466930698"); got != hongguoIdentityImported {
		t.Fatalf("导入身份被误判为 %s", got)
	}
	if got := d.hongguoIdentityLabel("3117036618305921", "3117036618305921"); got != hongguoIdentityAnonymous {
		t.Fatalf("匿名身份被误判为 %s", got)
	}
	if got := d.hongguoIdentityLabel("", ""); got != hongguoIdentityGenerated {
		t.Fatalf("空身份被误判为 %s", got)
	}
}

func TestHongguoMediaThrottleBacksOff(t *testing.T) {
	current := hongguoMediaNextInterval(0, 0)
	if current != hongguoMediaMinInterval {
		t.Fatalf("首个间隔 = %s，期望 %s", current, hongguoMediaMinInterval)
	}
	if got := hongguoMediaNextInterval(current, 1); got != hongguoMediaMinInterval {
		t.Fatalf("前两次请求不该拉长间隔，实际 %s", got)
	}
	for burst := 2; burst < hongguoMediaSustainedBurst; burst++ {
		current = hongguoMediaNextInterval(current, burst+1)
	}
	if current != hongguoMediaMaxInterval {
		t.Fatalf("连续请求应封顶在 %s，实际 %s", hongguoMediaMaxInterval, current)
	}
	// 长批量进一步放慢，避免整部剧下载长时间维持高密度。
	for burst := hongguoMediaSustainedBurst; burst < hongguoMediaSustainedBurst+40; burst++ {
		current = hongguoMediaNextInterval(current, burst+1)
	}
	if current != hongguoMediaSustainedInterval {
		t.Fatalf("长批量应放慢到 %s，实际 %s", hongguoMediaSustainedInterval, current)
	}
}

// 冷却结束后的探测只许发一个请求：探测失败必须立即重新熔断，
// 而不是再跑一轮「4 域名 × 2 身份」把风控分继续拉高。
func TestHongguoMediaCircuitProbeFailsFast(t *testing.T) {
	resetHongguoMediaState(t)
	downloader := &Downloader{cfg: Config{dataDir: t.TempDir()}, providerHosts: map[string]string{}}
	downloader.hongguoMediaCircuitFail(errHongguoEmptyBody)
	downloader.hongguoMediaCircuitFail(errHongguoEmptyBody)
	if !downloader.hongguoMediaCircuitOpen() {
		t.Fatal("两批空包后应熔断")
	}
	hongguoMediaCircuit.mu.Lock()
	hongguoMediaCircuit.state.BlockedUntil = time.Now().Add(-time.Second)
	hongguoMediaCircuit.mu.Unlock()
	if downloader.hongguoMediaCircuitOpen() {
		t.Fatal("冷却到期应进入探测")
	}
	if !downloader.hongguoMediaCircuitClaimProbe() {
		t.Fatal("冷却到期应领取到探测机会")
	}
	if !downloader.hongguoMediaCircuitProbing() {
		t.Fatal("领取后应处于单发探测状态")
	}
	downloader.hongguoMediaCircuitFail(errHongguoEmptyBody)
	if !downloader.hongguoMediaCircuitOpen() {
		t.Fatal("探测空包必须立即重新熔断")
	}
	if trips := hongguoMediaCircuit.state.Trips; trips != 2 {
		t.Fatalf("trips = %d, want 2", trips)
	}
}

// 反复失败时不能无限注册新设备：15 分钟内最多 2 套，超限直接明确失败，
// 不再伪造本地身份（本地随机 device_id 会稳定空包）。
func TestHongguoRegisterRateLimited(t *testing.T) {
	downloader := &Downloader{cfg: Config{dataDir: t.TempDir()}, providerHosts: map[string]string{}}
	if !downloader.hongguoRegisterAllowed() {
		t.Fatal("首次注册应允许")
	}
	if !downloader.hongguoRegisterAllowed() {
		t.Fatal("第二次注册应允许（一轮失败的上限）")
	}
	if downloader.hongguoRegisterAllowed() {
		t.Fatal("超过频率上限后应拒绝注册")
	}
	if downloader.hongguoRegisterAvailable() {
		t.Fatal("额度耗尽时 hongguoRegisterAvailable 应为 false")
	}
}

func TestHongguoMediaJitterStaysClose(t *testing.T) {
	base := 900 * time.Millisecond
	limit := base / 8
	for index := 0; index < 50; index++ {
		got := hongguoMediaJitter(base)
		if delta := got - base; delta > limit || delta < -limit {
			t.Fatalf("抖动 %s 超出 ±%s", delta, limit)
		}
	}
	if got := hongguoMediaJitter(0); got != 0 {
		t.Fatalf("零间隔不该抖动，实际 %s", got)
	}
}

// 跨天旧账不能继续顶档位：距上次熔断超过衰减窗口，冷却应回到 20 分钟档。
func TestHongguoMediaCircuitDecaysStaleTrips(t *testing.T) {
	dir := t.TempDir()
	d := &Downloader{cfg: Config{dataDir: dir}, providerHosts: map[string]string{}}
	if d.hongguoMediaCircuitOpen() {
		t.Fatal("circuit should start closed")
	}
	hongguoMediaCircuit.mu.Lock()
	hongguoMediaCircuit.state = hongguoMediaCircuitState{
		Trips:        3,
		LastTripAt:   time.Now().Add(-72 * time.Hour),
		LastProbeAt:  time.Now().Add(-72 * time.Hour),
		BlockedUntil: time.Now().Add(-time.Second),
	}
	hongguoMediaCircuit.mu.Unlock()
	if d.hongguoMediaCircuitOpen() {
		t.Fatal("冷却已过应放行探测")
	}
	d.hongguoMediaCircuitClaimProbe()
	d.hongguoMediaCircuitFail(errHongguoEmptyBody)
	remaining := d.hongguoMediaCircuitRemaining()
	if remaining > 25*time.Minute {
		t.Fatalf("隔了 3 天再失败应按第 1 档（20 分钟）冷却，实际 %s", remaining)
	}
	if trips := d.hongguoMediaCircuitTrips(); trips != 1 {
		t.Fatalf("衰减后连续次数应为 1，实际 %d", trips)
	}
}

// 熔断期内到点放行一次探测；探测仍空包只维持原冷却，不升级档位、不延长。
func TestHongguoMediaCircuitEarlyProbeKeepsCooldown(t *testing.T) {
	dir := t.TempDir()
	d := &Downloader{cfg: Config{dataDir: dir}, providerHosts: map[string]string{}}
	if d.hongguoMediaCircuitOpen() {
		t.Fatal("circuit should start closed")
	}
	deadline := time.Now().Add(2 * time.Hour)
	hongguoMediaCircuit.mu.Lock()
	hongguoMediaCircuit.state = hongguoMediaCircuitState{
		Trips:        3,
		LastTripAt:   time.Now().Add(-30 * time.Minute),
		LastProbeAt:  time.Now().Add(-30 * time.Minute),
		BlockedUntil: deadline,
	}
	hongguoMediaCircuit.mu.Unlock()

	if d.hongguoMediaCircuitOpen() {
		t.Fatal("熔断期内超过重试窗口应放行一次探测")
	}
	if !d.hongguoMediaCircuitClaimProbe() {
		t.Fatal("熔断期内到点应领取到探测机会")
	}
	if !d.hongguoMediaCircuitProbing() {
		t.Fatal("领取后应处于探测阶段")
	}
	d.hongguoMediaCircuitFail(errHongguoEmptyBody)
	if trips := d.hongguoMediaCircuitTrips(); trips != 3 {
		t.Fatalf("提前探测失败不该升级档位，连续次数应仍为 3，实际 %d", trips)
	}
	remaining := d.hongguoMediaCircuitRemaining()
	if remaining < 80*time.Minute {
		t.Fatalf("提前探测失败应维持原冷却，实际只剩 %s", remaining)
	}
	if !d.hongguoMediaCircuitOpen() {
		t.Fatal("探测失败后应立刻重新阻断")
	}
}

// 面向用户的提示不该直呼「风控」，否则容易被理解成账号被封。
func TestHongguoMediaFailureMessageAvoidsRiskWording(t *testing.T) {
	dir := t.TempDir()
	d := &Downloader{cfg: Config{dataDir: dir}, providerHosts: map[string]string{}}
	if d.hongguoMediaCircuitOpen() {
		t.Fatal("circuit should start closed")
	}
	d.hongguoMediaCircuitFail(errHongguoEmptyBody)
	d.hongguoMediaCircuitFail(errHongguoEmptyBody)
	message := d.hongguoMediaFailureMessage(errHongguoMediaCircuitOpen)
	if message == "" {
		t.Fatal("熔断期应有面向用户的提示")
	}
	for _, banned := range []string{"风控", "封号", "封禁"} {
		if strings.Contains(message, banned) {
			t.Fatalf("提示不该包含「%s」：%s", banned, message)
		}
	}
}

// 间隔很久的两次偶发空包不该攒成「连续空包」触发熔断。
func TestHongguoMediaCircuitEmptyDecayBetweenEpisodes(t *testing.T) {
	dir := t.TempDir()
	d := &Downloader{cfg: Config{dataDir: dir}, providerHosts: map[string]string{}}
	if d.hongguoMediaCircuitOpen() {
		t.Fatal("circuit should start closed")
	}
	// 15 分钟前已经空过一次。
	hongguoMediaCircuit.mu.Lock()
	hongguoMediaCircuit.state.LastEmptyAt = time.Now().Add(-15 * time.Minute)
	hongguoMediaCircuit.mu.Unlock()
	d.hongguoMediaCircuitFail(errHongguoEmptyBody)
	if d.hongguoMediaCircuitOpen() {
		t.Fatal("间隔 15 分钟的第二次偶发应重新计数，不该熔断")
	}
	// 两分钟内再空一次：连续空包，达到阈值熔断。
	d.hongguoMediaCircuitFail(errHongguoEmptyBody)
	if !d.hongguoMediaCircuitOpen() {
		t.Fatal("短间隔连续两次空包应熔断")
	}
}

// 查询熔断状态绝不能消耗探测机会（12-03 卡死的直接原因）。
// 客户端在熔断期内会反复查询状态/构造请求，若每次查询都刷新 LastProbeAt，
// 探测窗口就永远到不了，明明服务端已恢复却一直短路到 360p。
func TestHongguoMediaCircuitQueryDoesNotConsumeProbe(t *testing.T) {
	dir := t.TempDir()
	d := &Downloader{cfg: Config{dataDir: dir}, providerHosts: map[string]string{}}
	// 先触发一次 Ensure，让 loaded/dir 对齐当前目录，再手动写入状态。
	d.hongguoMediaCircuitOpen()
	lastProbe := time.Now().Add(-time.Minute) // 距上次探测仅 1 分钟，未到 20 分钟窗口
	hongguoMediaCircuit.mu.Lock()
	hongguoMediaCircuit.state = hongguoMediaCircuitState{
		Trips:        3,
		LastTripAt:   time.Now().Add(-30 * time.Minute),
		LastProbeAt:  lastProbe,
		BlockedUntil: time.Now().Add(time.Hour),
	}
	hongguoMediaCircuit.mu.Unlock()

	for i := 0; i < 20; i++ {
		if !d.hongguoMediaCircuitOpen() {
			t.Fatalf("第 %d 次查询：熔断期内不该放行", i+1)
		}
	}
	hongguoMediaCircuit.mu.Lock()
	still := hongguoMediaCircuit.state.LastProbeAt
	probe := hongguoMediaCircuit.state.Probe
	hongguoMediaCircuit.mu.Unlock()
	if !still.Equal(lastProbe) {
		t.Fatalf("查询刷新了 LastProbeAt：%v → %v", lastProbe, still)
	}
	if probe {
		t.Fatal("查询不该把状态改成探测中")
	}
	// 把时间推到探测窗口外，仍能正常领取到探测机会。
	hongguoMediaCircuit.mu.Lock()
	hongguoMediaCircuit.state.LastProbeAt = time.Now().Add(-30 * time.Minute)
	hongguoMediaCircuit.mu.Unlock()
	if !d.hongguoMediaCircuitClaimProbe() {
		t.Fatal("到点后应能领取探测机会")
	}
}

// 领取探测后若请求没发出去（域名冷却等提前返回），机会不算浪费：
// 未领取前反复进入取流路径，探测状态保持干净，只有 claimProbe 才落盘。
func TestHongguoMediaCircuitProbeOnlyClaimedAtRequest(t *testing.T) {
	dir := t.TempDir()
	d := &Downloader{cfg: Config{dataDir: dir}, providerHosts: map[string]string{}}
	d.hongguoMediaCircuitOpen() // 对齐 loaded/dir
	lastProbe := time.Now().Add(-30 * time.Minute)
	hongguoMediaCircuit.mu.Lock()
	hongguoMediaCircuit.state = hongguoMediaCircuitState{
		Trips:        2,
		LastTripAt:   lastProbe,
		LastProbeAt:  lastProbe,
		BlockedUntil: time.Now().Add(time.Hour),
	}
	hongguoMediaCircuit.mu.Unlock()

	// probeDue 是纯查询，四次调用都不改变落盘状态。
	for i := 0; i < 4; i++ {
		if !d.hongguoMediaCircuitProbeDue() {
			t.Fatalf("第 %d 次：到点应允许探测", i+1)
		}
	}
	hongguoMediaCircuit.mu.Lock()
	unchanged := hongguoMediaCircuit.state.LastProbeAt
	notProbing := hongguoMediaCircuit.state.Probe
	hongguoMediaCircuit.mu.Unlock()
	if !unchanged.Equal(lastProbe) || notProbing {
		t.Fatalf("探测判断污染了状态：LastProbeAt=%v Probe=%v", unchanged, notProbing)
	}
	// 真正要发请求时才领取。
	if !d.hongguoMediaCircuitClaimProbe() {
		t.Fatal("应领取到探测机会")
	}
	// 领取后重复领取不该再次刷新时间（避免并发多个集各领一次）。
	hongguoMediaCircuit.mu.Lock()
	claimedAt := hongguoMediaCircuit.state.LastProbeAt
	hongguoMediaCircuit.mu.Unlock()
	d.hongguoMediaCircuitClaimProbe()
	hongguoMediaCircuit.mu.Lock()
	reclaimedAt := hongguoMediaCircuit.state.LastProbeAt
	hongguoMediaCircuit.mu.Unlock()
	if !reclaimedAt.Equal(claimedAt) {
		t.Fatalf("重复领取刷新了探测时间：%v → %v", claimedAt, reclaimedAt)
	}
}
