package core

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestHongguoTTPackEnvelope(t *testing.T) {
	first := hongguoTTPack([]byte("ss_app_log"))
	if len(first) < 6+len(hongguoTTPrefix)+16 {
		t.Fatalf("封装结果过短: %d", len(first))
	}
	if !bytes.Equal(first[:6], []byte{0x74, 0x63, 0x05, 0x10, 0x00, 0x00}) {
		t.Fatalf("信封头不正确: %x", first[:6])
	}
	if !bytes.Equal(first[6:38], hongguoTTPrefix) {
		t.Fatal("封装前缀不正确")
	}
	if len(first)%16 != 6 {
		t.Fatalf("密文长度必须是 16 的倍数，实际总长 %d", len(first))
	}
	if !bytes.Equal(first, hongguoTTPack([]byte("ss_app_log"))) {
		t.Fatal("同一输入的封装结果应当一致")
	}
	if bytes.Equal(first, hongguoTTPack([]byte("ss_app_loG"))) {
		t.Fatal("不同输入不应得到相同密文")
	}
}

func TestHongguoRegisterBodyCarriesIdentity(t *testing.T) {
	body := hongguoRegisterBody(time.Unix(1700000000, 0), "cdid-value", "req-value")
	if len(body) == 0 {
		t.Fatal("注册包构造失败")
	}
	if !bytes.Equal(body[:6], []byte{0x74, 0x63, 0x05, 0x10, 0x00, 0x00}) {
		t.Fatalf("注册包未套 tt-data 信封: %x", body[:6])
	}
}

func TestParseHongguoRegisterResponse(t *testing.T) {
	deviceID, installID, err := parseHongguoRegisterResponse([]byte(`{"device_id":2117036618305920,"install_id":2117036618310016,"device_id_str":"2117036618305920","install_id_str":"2117036618310016"}`))
	if err != nil || deviceID != "2117036618305920" || installID != "2117036618310016" {
		t.Fatalf("解析注册响应失败: %s / %s %v", deviceID, installID, err)
	}
	deviceID, installID, err = parseHongguoRegisterResponse([]byte(`{"device_id":8816677376,"install_id":8816681472}`))
	if err != nil || deviceID != "8816677376" || installID != "8816681472" {
		t.Fatalf("纯数字身份解析失败: %s / %s %v", deviceID, installID, err)
	}
	for _, payload := range []string{
		`{"device_id":0,"install_id":0}`,
		`{"device_id_str":"0","install_id_str":"0"}`,
		`{"device_id_str":"","install_id_str":""}`,
		`not json`,
	} {
		if _, _, err := parseHongguoRegisterResponse([]byte(payload)); err == nil {
			t.Fatalf("无效响应应当报错: %s", payload)
		}
	}
}

func TestHongguoAnonymousDeviceArchive(t *testing.T) {
	directory := t.TempDir()
	d := &Downloader{cfg: Config{dataDir: directory}, providerHosts: map[string]string{}}
	if _, ok := d.loadHongguoAnonymousDevice(); ok {
		t.Fatal("初始状态不应有注册档案")
	}
	d.storeHongguoAnonymousDevice(hongguoAnonymousDevice{DeviceID: "2117036618305920", InstallID: "2117036618310016"})
	entry, ok := d.loadHongguoAnonymousDevice()
	if !ok || entry.DeviceID != "2117036618305920" || entry.CreatedAt.IsZero() {
		t.Fatalf("档案读取失败: %+v ok=%v", entry, ok)
	}
	path := filepath.Join(directory, hongguoAnonymousDeviceFile)
	if err := os.WriteFile(path, []byte(`{"deviceId":"bad","installId":""}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := d.loadHongguoAnonymousDevice(); ok {
		t.Fatal("非法档案必须被忽略")
	}
	d.dropHongguoAnonymousDevice()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("档案未被删除: %v", err)
	}
}

// hongguoSwitchTransport 模拟网关：主域一律返回空 body，备用域正常下发。
type hongguoSwitchTransport struct {
	mu            sync.Mutex
	registrations int
	mediaHosts    []string
	mediaDevices  []string
}

func (transport *hongguoSwitchTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	reply := func(status int, body string) (*http.Response, error) {
		return &http.Response{
			StatusCode:    status,
			Header:        http.Header{"Content-Type": []string{"application/json"}},
			Body:          io.NopCloser(strings.NewReader(body)),
			ContentLength: int64(len(body)),
			Request:       request,
		}, nil
	}
	if request.URL.Path == hongguoRegisterPath {
		transport.mu.Lock()
		transport.registrations++
		sequence := transport.registrations
		transport.mu.Unlock()
		device := strconv.Itoa(2117036618305920 + sequence)
		install := strconv.Itoa(2117036618310016 + sequence)
		return reply(http.StatusOK, `{"device_id":`+device+`,"install_id":`+install+`,"device_id_str":"`+device+`","install_id_str":"`+install+`"}`)
	}
	body, _ := io.ReadAll(request.Body)
	var payload struct {
		Mixed map[string][]string `json:"mixed_video_id_map"`
	}
	_ = json.Unmarshal(body, &payload)
	transport.mu.Lock()
	transport.mediaHosts = append(transport.mediaHosts, request.URL.Host)
	transport.mediaDevices = append(transport.mediaDevices, request.URL.Query().Get("device_id"))
	transport.mu.Unlock()
	if request.URL.Host == strings.TrimPrefix(hongguoAppMediaHosts[0], "https://") {
		return reply(http.StatusOK, "")
	}
	return reply(http.StatusOK, hongguoBatchResponse(payload.Mixed["1004"], time.Now().Add(30*time.Minute).Unix()))
}

func TestHongguoMediaBatchRotatesHostAndDevice(t *testing.T) {
	resetHongguoMediaState(t)
	transport := &hongguoSwitchTransport{}
	d := &Downloader{cfg: Config{dataDir: t.TempDir(), Retries: 1, PageSize: 30},
		client: &http.Client{Transport: transport}, limiter: newRequestLimiter(8, 0), providerHosts: map[string]string{}}
	hongguoRiskCircuit.mu.Lock()
	hongguoRiskCircuit.failures, hongguoRiskCircuit.blockedUntil = 0, time.Time{}
	hongguoRiskCircuit.mu.Unlock()

	const videoID = "7700000000000010001"
	media, err := d.resolveHongguoSignedMediaForEpisode(context.Background(), "", videoID)
	if err != nil {
		t.Fatalf("空响应后应换域换身份重试: %v", err)
	}
	if media.Quality != 720 || len(media.CENCKey) != 16 {
		t.Fatalf("重试后的媒体结果异常: %+v", media)
	}
	transport.mu.Lock()
	defer transport.mu.Unlock()
	if len(transport.mediaHosts) < 2 {
		t.Fatalf("应至少尝试两个域，实际 %v", transport.mediaHosts)
	}
	last := transport.mediaHosts[len(transport.mediaHosts)-1]
	if last == transport.mediaHosts[0] {
		t.Fatalf("应换到备用域，实际 %v", transport.mediaHosts)
	}
	// 换域就够了，不该在第一次空响应就把刚注册的身份丢掉。
	if transport.registrations != 1 {
		t.Fatalf("同一身份换域即可，实际注册 %d 次", transport.registrations)
	}
	first := transport.mediaDevices[0]
	for _, deviceID := range transport.mediaDevices {
		if deviceID != first {
			t.Fatalf("换域重试应复用身份，实际 %v", transport.mediaDevices)
		}
	}
}

// 三个域都空才判定身份被判重，换一套新身份后再取流。
type hongguoStaleIdentityTransport struct {
	mu            sync.Mutex
	registrations int
	mediaCalls    int
	usedDevices   []string
}

func (transport *hongguoStaleIdentityTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	reply := func(status int, body string) (*http.Response, error) {
		return &http.Response{
			StatusCode:    status,
			Header:        http.Header{"Content-Type": []string{"application/json"}},
			Body:          io.NopCloser(strings.NewReader(body)),
			ContentLength: int64(len(body)),
			Request:       request,
		}, nil
	}
	if request.URL.Path == hongguoRegisterPath {
		transport.mu.Lock()
		transport.registrations++
		sequence := transport.registrations
		transport.mu.Unlock()
		device := strconv.Itoa(3117036618305920 + sequence)
		install := strconv.Itoa(3117036618310016 + sequence)
		return reply(http.StatusOK, `{"device_id_str":"`+device+`","install_id_str":"`+install+`"}`)
	}
	deviceID := request.URL.Query().Get("device_id")
	transport.mu.Lock()
	transport.mediaCalls++
	transport.usedDevices = append(transport.usedDevices, deviceID)
	transport.mu.Unlock()
	// 第一套身份在所有域都被判重，第二套才正常。
	if deviceID == "3117036618305921" {
		return reply(http.StatusOK, "")
	}
	body, _ := io.ReadAll(request.Body)
	var payload struct {
		Mixed map[string][]string `json:"mixed_video_id_map"`
	}
	_ = json.Unmarshal(body, &payload)
	return reply(http.StatusOK, hongguoBatchResponse(payload.Mixed["1004"], time.Now().Add(30*time.Minute).Unix()))
}

// 整轮空包不再当成「身份被封」：不重新注册、不拉黑、不丢档案，只交给熔断退避。
// 社区实测已确认空包多来自「身份未注册 / 瞬时限流 / 该集无线路」，换身份只会白烧注册额度。
func TestHongguoMediaKeepsIdentityAfterAllHostsEmpty(t *testing.T) {
	resetHongguoMediaState(t)
	hongguoIdentityPenalty.mu.Lock()
	hongguoIdentityPenalty.until = nil
	hongguoIdentityPenalty.mu.Unlock()
	t.Cleanup(func() {
		hongguoIdentityPenalty.mu.Lock()
		hongguoIdentityPenalty.until = nil
		hongguoIdentityPenalty.mu.Unlock()
	})
	transport := &hongguoStaleIdentityTransport{}
	d := &Downloader{cfg: Config{dataDir: t.TempDir(), Retries: 1, PageSize: 30},
		client: &http.Client{Transport: transport}, limiter: newRequestLimiter(8, 0), providerHosts: map[string]string{}}
	hongguoRiskCircuit.mu.Lock()
	hongguoRiskCircuit.failures, hongguoRiskCircuit.blockedUntil = 0, time.Time{}
	hongguoRiskCircuit.mu.Unlock()

	_, err := d.resolveHongguoSignedMediaForEpisode(context.Background(), "", "7700000000000010001")
	if !errors.Is(err, errHongguoEmptyBody) {
		t.Fatalf("整轮空包应报空包，实际 %v", err)
	}
	if transport.registrations != 1 {
		t.Fatalf("空包不应触发重新注册，实际注册 %d 次", transport.registrations)
	}
	// 身份保留：既不换也不拉黑，等熔断冷却后再用同一身份探测。
	client := d.hongguoClient()
	client.mu.Lock()
	inUse := client.state.MediaDeviceID
	client.mu.Unlock()
	if inUse != "3117036618305921" {
		t.Fatalf("空包后应保留原身份，实际 %q", inUse)
	}
	if entry, found := d.loadHongguoAnonymousDevice(); !found || entry.DeviceID != "3117036618305921" {
		t.Fatal("空包后不应丢弃匿名身份档案")
	}
	if hongguoIdentityRejected("3117036618305921") {
		t.Fatal("匿名身份空包不应进入拉黑名单")
	}
}

// /v1/ 返回空包时改打 default / preload 路径，既不用换身份也不用重新注册。
type hongguoPathFallbackTransport struct {
	mu            sync.Mutex
	registrations int
	paths         []string
}

func (transport *hongguoPathFallbackTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	reply := func(status int, body string) (*http.Response, error) {
		return &http.Response{
			StatusCode:    status,
			Header:        http.Header{"Content-Type": []string{"application/json"}},
			Body:          io.NopCloser(strings.NewReader(body)),
			ContentLength: int64(len(body)),
			Request:       request,
		}, nil
	}
	if request.URL.Path == hongguoRegisterPath {
		transport.mu.Lock()
		transport.registrations++
		transport.mu.Unlock()
		return reply(http.StatusOK, `{"device_id_str":"4117036618305920","install_id_str":"4117036618310016"}`)
	}
	transport.mu.Lock()
	transport.paths = append(transport.paths, request.URL.Path)
	transport.mu.Unlock()
	if request.URL.Path == "/novel/player/multi_video_model/v1/" {
		// 有响应但拿不到该集数据：这类才值得换路径重试（0 字节属通道级判定，直接停）。
		return reply(http.StatusOK, `{"Code":0,"data":{}}`)
	}
	body, _ := io.ReadAll(request.Body)
	if request.Header.Get("Content-Encoding") == "gzip" {
		if reader, err := gzip.NewReader(bytes.NewReader(body)); err == nil {
			body, _ = io.ReadAll(reader)
			_ = reader.Close()
		}
	}
	var payload struct {
		Mixed map[string][]string `json:"mixed_video_id_map"`
	}
	_ = json.Unmarshal(body, &payload)
	return reply(http.StatusOK, hongguoBatchResponse(payload.Mixed["1004"], time.Now().Add(30*time.Minute).Unix()))
}

func TestHongguoMediaFallsBackToAlternateEndpoints(t *testing.T) {
	resetHongguoMediaState(t)
	hongguoIdentityPenalty.mu.Lock()
	hongguoIdentityPenalty.until = nil
	hongguoIdentityPenalty.mu.Unlock()
	t.Cleanup(func() {
		hongguoIdentityPenalty.mu.Lock()
		hongguoIdentityPenalty.until = nil
		hongguoIdentityPenalty.mu.Unlock()
	})
	transport := &hongguoPathFallbackTransport{}
	d := &Downloader{cfg: Config{dataDir: t.TempDir(), Retries: 1, PageSize: 30},
		client: &http.Client{Transport: transport}, limiter: newRequestLimiter(8, 0), providerHosts: map[string]string{}}
	hongguoRiskCircuit.mu.Lock()
	hongguoRiskCircuit.failures, hongguoRiskCircuit.blockedUntil = 0, time.Time{}
	hongguoRiskCircuit.mu.Unlock()

	media, err := d.resolveHongguoSignedMediaForEpisode(context.Background(), "", "7700000000000010001")
	if err != nil {
		t.Fatalf("/v1/ 空包后应回落其他路径: %v", err)
	}
	if media.Quality != 720 {
		t.Fatalf("媒体结果异常: %+v", media)
	}
	// 首次取流注册一次即可，路径回落不应再换身份。
	if transport.registrations != 1 {
		t.Fatalf("路径回落不应重新注册，实际注册 %d 次", transport.registrations)
	}
	if len(transport.paths) != 2 || transport.paths[1] != "/novel/player/multi_video_model/default/v1/" {
		t.Fatalf("回退路径不正确: %v", transport.paths)
	}
}

// 记住的取流线路优先使用，避免每次重试都打一遍完整矩阵。
type hongguoEndpointRecordTransport struct {
	mu       sync.Mutex
	requests []string
	emptyFor map[string]bool
}

func (transport *hongguoEndpointRecordTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	key := request.URL.Host + request.URL.Path
	transport.mu.Lock()
	transport.requests = append(transport.requests, key)
	empty := transport.emptyFor[key]
	transport.mu.Unlock()
	reply := func(status int, body string) (*http.Response, error) {
		return &http.Response{
			StatusCode:    status,
			Header:        http.Header{"Content-Type": []string{"application/json"}},
			Body:          io.NopCloser(strings.NewReader(body)),
			ContentLength: int64(len(body)),
			Request:       request,
		}, nil
	}
	if empty {
		return reply(http.StatusOK, "")
	}
	body, _ := io.ReadAll(request.Body)
	if request.Header.Get("Content-Encoding") == "gzip" {
		if reader, err := gzip.NewReader(bytes.NewReader(body)); err == nil {
			body, _ = io.ReadAll(reader)
			_ = reader.Close()
		}
	}
	var payload struct {
		Mixed map[string][]string `json:"mixed_video_id_map"`
	}
	_ = json.Unmarshal(body, &payload)
	return reply(http.StatusOK, hongguoBatchResponse(payload.Mixed["1004"], time.Now().Add(30*time.Minute).Unix()))
}

func hongguoImportedIdentityDir(t *testing.T) string {
	t.Helper()
	directory := t.TempDir()
	override := `{"deviceId":"3731082099830167","installId":"709657626161795"}`
	if err := os.WriteFile(filepath.Join(directory, hongguoDeviceOverrideFile), []byte(override), 0o600); err != nil {
		t.Fatal(err)
	}
	return directory
}

func TestHongguoMediaUsesRememberedEndpoint(t *testing.T) {
	resetHongguoMediaState(t)
	directory := hongguoImportedIdentityDir(t)
	preferred := hongguoMediaEndpoint{Host: "https://api5-normal-sinfonlinea.fqnovel.com", Path: "/novel/player/multi_video_model/default/v1/", UpdatedAt: time.Now()}
	encoded, _ := json.Marshal(preferred)
	if err := os.WriteFile(filepath.Join(directory, hongguoMediaEndpointFile), encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	transport := &hongguoEndpointRecordTransport{}
	d := &Downloader{cfg: Config{dataDir: directory, Retries: 1, PageSize: 30},
		client: &http.Client{Transport: transport}, limiter: newRequestLimiter(8, 0), providerHosts: map[string]string{}}
	hongguoRiskCircuit.mu.Lock()
	hongguoRiskCircuit.failures, hongguoRiskCircuit.blockedUntil = 0, time.Time{}
	hongguoRiskCircuit.mu.Unlock()

	if _, err := d.resolveHongguoSignedMediaForEpisode(context.Background(), "", "7700000000000010001"); err != nil {
		t.Fatal(err)
	}
	transport.mu.Lock()
	first := transport.requests[0]
	transport.mu.Unlock()
	if first != "api5-normal-sinfonlinea.fqnovel.com/novel/player/multi_video_model/default/v1/" {
		t.Fatalf("应优先进记住的线路，实际 %s", first)
	}
}

func TestHongguoMediaRemembersWorkingEndpoint(t *testing.T) {
	resetHongguoMediaState(t)
	directory := hongguoImportedIdentityDir(t)
	transport := &hongguoEndpointRecordTransport{emptyFor: map[string]bool{
		"api5-normal-sinfonlineb.fqnovel.com/novel/player/multi_video_model/v1/": true,
	}}
	d := &Downloader{cfg: Config{dataDir: directory, Retries: 1, PageSize: 30},
		client: &http.Client{Transport: transport}, limiter: newRequestLimiter(8, 0), providerHosts: map[string]string{}}
	hongguoRiskCircuit.mu.Lock()
	hongguoRiskCircuit.failures, hongguoRiskCircuit.blockedUntil = 0, time.Time{}
	hongguoRiskCircuit.mu.Unlock()

	if _, err := d.resolveHongguoSignedMediaForEpisode(context.Background(), "", "7700000000000010001"); err != nil {
		t.Fatal(err)
	}
	// 空包不再逐条试路径，而是直接换域：记住的应是真正成功的「备用域 + 原路径」。
	entry, ok := d.loadHongguoMediaEndpoint()
	if !ok || entry.Path != "/novel/player/multi_video_model/v1/" || entry.Host == hongguoAppMediaHosts[0] {
		t.Fatalf("未记住可用线路: %+v ok=%v", entry, ok)
	}
}

// 导入的真实身份被判重时必须自动换成已注册的匿名身份，而不是一直用它重试。
type hongguoRejectedImportTransport struct {
	mu               sync.Mutex
	registrations    int
	successDeviceIDs []string
	importedDeviceID string
}

func (transport *hongguoRejectedImportTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	reply := func(status int, body string) (*http.Response, error) {
		return &http.Response{
			StatusCode:    status,
			Header:        http.Header{"Content-Type": []string{"application/json"}},
			Body:          io.NopCloser(strings.NewReader(body)),
			ContentLength: int64(len(body)),
			Request:       request,
		}, nil
	}
	if request.URL.Path == hongguoRegisterPath {
		transport.mu.Lock()
		transport.registrations++
		sequence := transport.registrations
		transport.mu.Unlock()
		device := strconv.Itoa(2117036618305920 + sequence)
		install := strconv.Itoa(2117036618310016 + sequence)
		return reply(http.StatusOK, `{"device_id_str":"`+device+`","install_id_str":"`+install+`"}`)
	}
	deviceID := request.URL.Query().Get("device_id")
	if deviceID == transport.importedDeviceID {
		return reply(http.StatusOK, "")
	}
	body, _ := io.ReadAll(request.Body)
	var payload struct {
		Mixed map[string][]string `json:"mixed_video_id_map"`
	}
	_ = json.Unmarshal(body, &payload)
	transport.mu.Lock()
	transport.successDeviceIDs = append(transport.successDeviceIDs, deviceID)
	transport.mu.Unlock()
	return reply(http.StatusOK, hongguoBatchResponse(payload.Mixed["1004"], time.Now().Add(30*time.Minute).Unix()))
}

// 导入的真实身份空包时：不拉黑、不换身份、不注册新设备。
// 空包可能只是瞬时限流或该集无 App 线路，拉黑用户真实身份是不可逆的伤害。
func TestHongguoMediaKeepsImportedDeviceWhenEmpty(t *testing.T) {
	resetHongguoMediaState(t)
	hongguoIdentityPenalty.mu.Lock()
	hongguoIdentityPenalty.until = nil
	hongguoIdentityPenalty.mu.Unlock()
	t.Cleanup(func() {
		hongguoIdentityPenalty.mu.Lock()
		hongguoIdentityPenalty.until = nil
		hongguoIdentityPenalty.mu.Unlock()
	})

	directory := t.TempDir()
	imported := "3731082099830167"
	if err := os.WriteFile(filepath.Join(directory, hongguoDeviceOverrideFile), []byte(`{"deviceId":"`+imported+`","installId":"709657626161795"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	transport := &hongguoRejectedImportTransport{importedDeviceID: imported}
	d := &Downloader{cfg: Config{dataDir: directory, Retries: 1, PageSize: 30},
		client: &http.Client{Transport: transport}, limiter: newRequestLimiter(8, 0), providerHosts: map[string]string{}}
	hongguoRiskCircuit.mu.Lock()
	hongguoRiskCircuit.failures, hongguoRiskCircuit.blockedUntil = 0, time.Time{}
	hongguoRiskCircuit.mu.Unlock()

	_, err := d.resolveHongguoSignedMediaForEpisode(context.Background(), "", "7700000000000010001")
	if !errors.Is(err, errHongguoEmptyBody) {
		t.Fatalf("应为空包结论，实际 %v", err)
	}
	if transport.registrations != 0 {
		t.Fatalf("真实身份空包不应注册新设备，实际注册 %d 次", transport.registrations)
	}
	if len(transport.successDeviceIDs) != 0 {
		t.Fatalf("不应换用其他身份成功取流: %v", transport.successDeviceIDs)
	}
	if hongguoIdentityRejected(imported) {
		t.Fatal("真实的导入身份不应因为空包被拉黑")
	}
}

func TestHongguoMediaIdentityPrefersImportedDevice(t *testing.T) {
	directory := t.TempDir()
	d := &Downloader{cfg: Config{dataDir: directory}, providerHosts: map[string]string{}}
	d.storeHongguoAnonymousDevice(hongguoAnonymousDevice{DeviceID: "2117036618305920", InstallID: "2117036618310016"})
	override := []byte(`{"deviceId":"3731082099830167","installId":"709657626161795"}`)
	if err := os.WriteFile(filepath.Join(directory, hongguoDeviceOverrideFile), override, 0o600); err != nil {
		t.Fatal(err)
	}
	deviceID, installID := d.hongguoMediaDevice()
	if deviceID != "3731082099830167" || installID != "709657626161795" {
		t.Fatalf("导入身份优先级不正确: %s / %s", deviceID, installID)
	}
	if err := os.Remove(filepath.Join(directory, hongguoDeviceOverrideFile)); err != nil {
		t.Fatal(err)
	}
	deviceID, installID = d.hongguoMediaDevice()
	if deviceID != "2117036618305920" || installID != "2117036618310016" {
		t.Fatalf("应回落到注册档案: %s / %s", deviceID, installID)
	}
}
