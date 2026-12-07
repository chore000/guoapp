package core

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 红果 App 取流：/novel/player/multi_video_model/v1/ 需要完整的 App 签名头
// （x-gorgon / x-helios / x-medusa 等），并配合新的设备标识；
// 旧接口 /novel/player/video_model/v1/ 站点已不再下发数据，仅保留作兜底。

var errHongguoEmptyBody = errors.New("红果取流接口返回空包（HTTP 200 但响应体 0 字节）")

// 取流备用域：主域空响应或超时后轮换，实测三个域都能下发 video_model。
// 收敛到两个：漫剧域（sinfnormal）优先，短剧主域兜底；sinfonlinea / hl 在历次
// 风控记录里与主域同空同通，多留一个只是让失败时多发一个请求。
var hongguoAppMediaHosts = []string{
	hongguoAppBaseURL,
	"https://api5-normal-sinfonlinea.fqnovel.com",
}

// 取流线路（域 + 路径）会被红果随时调整：成功一次后记住组合并落盘，
// 下次优先使用；失败则按完整矩阵重新探测，成功后刷新记忆。
const (
	hongguoMediaEndpointFile = "hongguo-media-endpoint.json"
	hongguoMediaEndpointTTL  = 6 * time.Hour
)

type hongguoMediaEndpoint struct {
	Host      string    `json:"host"`
	Path      string    `json:"path"`
	Gzip      bool      `json:"gzip"`
	UpdatedAt time.Time `json:"updatedAt"`
}

func (downloader *Downloader) hongguoMediaEndpointPath() string {
	if downloader.cfg.dataDir == "" {
		return ""
	}
	return filepath.Join(downloader.cfg.dataDir, hongguoMediaEndpointFile)
}

func (downloader *Downloader) loadHongguoMediaEndpoint() (hongguoMediaEndpoint, bool) {
	path := downloader.hongguoMediaEndpointPath()
	if path == "" {
		return hongguoMediaEndpoint{}, false
	}
	content, err := os.ReadFile(path)
	if err != nil || len(content) == 0 {
		return hongguoMediaEndpoint{}, false
	}
	var entry hongguoMediaEndpoint
	if json.Unmarshal(content, &entry) != nil {
		return hongguoMediaEndpoint{}, false
	}
	if time.Since(entry.UpdatedAt) > hongguoMediaEndpointTTL {
		return hongguoMediaEndpoint{}, false
	}
	if !slices.Contains(downloader.hongguoMediaHostCandidates(), entry.Host) {
		return hongguoMediaEndpoint{}, false
	}
	for _, variant := range hongguoMediaPaths {
		if variant.path == entry.Path {
			return hongguoMediaEndpoint{Host: entry.Host, Path: entry.Path, Gzip: variant.gzip, UpdatedAt: entry.UpdatedAt}, true
		}
	}
	return hongguoMediaEndpoint{}, false
}

func (downloader *Downloader) storeHongguoMediaEndpoint(host, path string, gzip bool) {
	if downloader.hongguoMediaEndpointPath() == "" {
		return
	}
	if current, ok := downloader.loadHongguoMediaEndpoint(); ok && current.Host == host && current.Path == path {
		return
	}
	entry := hongguoMediaEndpoint{Host: host, Path: path, Gzip: gzip, UpdatedAt: time.Now()}
	encoded, err := json.Marshal(entry)
	if err != nil {
		return
	}
	_ = os.WriteFile(downloader.hongguoMediaEndpointPath(), encoded, 0o600)
	downloader.recordDiagnostic(diagnosticEvent{
		Event:   "hongguo_media_endpoint",
		Host:    hostOfAddress(host),
		Message: fmt.Sprintf("红果取流线路切换为 %s%s", host, path),
	})
}

func (downloader *Downloader) hongguoMediaHostOrder() []string {
	order := downloader.hongguoMediaHostCandidates()
	if preferred, ok := downloader.loadHongguoMediaEndpoint(); ok {
		for index, host := range order {
			if host == preferred.Host {
				copy(order[1:index+1], order[:index])
				order[0] = host
				break
			}
		}
	}
	return order
}

func (downloader *Downloader) hongguoMediaPathOrder() []hongguoMediaPath {
	order := append([]hongguoMediaPath(nil), hongguoMediaPaths...)
	// 记忆端点优先：跑通过的组合排最前；ZGJ_HONGGUO_MEDIA_PATH=preload 时
	// 再把 preload 提到主路，用于单变量对照新档位。
	if preferred, ok := downloader.loadHongguoMediaEndpoint(); ok {
		for index, variant := range order {
			if variant.path == preferred.Path {
				copy(order[1:index+1], order[:index])
				order[0] = variant
				break
			}
		}
	}
	if hongguoLowCostFromEnv().preferPreload {
		for index, variant := range order {
			if strings.Contains(variant.path, "/preload/v1") {
				copy(order[1:index+1], order[:index])
				order[0] = variant
				break
			}
		}
	}
	return order
}

var hongguoRiskCircuit struct {
	mu           sync.Mutex
	failures     int
	blockedUntil time.Time
}

const (
	hongguoRiskFailureLimit = 3
	hongguoRiskCooldown     = 3 * time.Minute
)

func hongguoRiskBlocked() bool {
	hongguoRiskCircuit.mu.Lock()
	defer hongguoRiskCircuit.mu.Unlock()
	return time.Now().Before(hongguoRiskCircuit.blockedUntil)
}

func hongguoRiskObserve(err error) {
	hongguoRiskCircuit.mu.Lock()
	defer hongguoRiskCircuit.mu.Unlock()
	if err == nil {
		hongguoRiskCircuit.failures = 0
		hongguoRiskCircuit.blockedUntil = time.Time{}
		return
	}
	if !errors.Is(err, errHongguoEmptyBody) {
		return
	}
	hongguoRiskCircuit.failures++
	if hongguoRiskCircuit.failures >= hongguoRiskFailureLimit {
		hongguoRiskCircuit.blockedUntil = time.Now().Add(hongguoRiskCooldown)
		hongguoRiskCircuit.failures = 0
	}
}

// hongguoDeviceOverrideFile 存放从真实红果 App 导入的设备身份。
// 取流网关只对"服务端注册过"的 device_id 正常下发；本地随机生成的标识会被判为陌生
// 设备，返回 HTTP 200 + 空 body。文件名固定，放在应用数据目录便于用户替换。
const hongguoDeviceOverrideFile = "hongguo-device.json"

type hongguoDeviceOverride struct {
	DeviceID  string `json:"deviceId"`
	InstallID string `json:"installId"`
	CDID      string `json:"cdid,omitempty"`
	Klink     string `json:"klinkEgdi,omitempty"`
}

// importedHongguoDevice 读取导入的真实设备身份；未提供时返回 false。
func (downloader *Downloader) importedHongguoDevice() (string, string, bool) {
	dataDir := downloader.cfg.dataDir
	if dataDir == "" {
		return "", "", false
	}
	content, err := os.ReadFile(filepath.Join(dataDir, hongguoDeviceOverrideFile))
	if err != nil || len(content) == 0 {
		return "", "", false
	}
	var entry hongguoDeviceOverride
	if err := json.Unmarshal(content, &entry); err != nil {
		return "", "", false
	}
	deviceID, installID := strings.TrimSpace(entry.DeviceID), strings.TrimSpace(entry.InstallID)
	if !hongguoNumericID.MatchString(deviceID) || !hongguoNumericID.MatchString(installID) {
		return "", "", false
	}
	return deviceID, installID, true
}

// hongguoManjuCredential 读取漫剧通道需要的渠道参数（cdid / klink_egdi）。
// 缺少任一项时该通道不可用，取流退回短剧通道。
func (downloader *Downloader) hongguoManjuCredential() (hongguoManjuCredential, bool) {
	dataDir := downloader.cfg.dataDir
	if dataDir == "" {
		return hongguoManjuCredential{}, false
	}
	content, err := os.ReadFile(filepath.Join(dataDir, hongguoDeviceOverrideFile))
	if err != nil || len(content) == 0 {
		return hongguoManjuCredential{}, false
	}
	var entry hongguoDeviceOverride
	if err := json.Unmarshal(content, &entry); err != nil {
		return hongguoManjuCredential{}, false
	}
	credential := hongguoManjuCredential{
		DeviceID: strings.TrimSpace(entry.DeviceID), InstallID: strings.TrimSpace(entry.InstallID),
		CDID: strings.TrimSpace(entry.CDID), Klink: strings.TrimSpace(entry.Klink),
	}
	if !hongguoNumericID.MatchString(credential.DeviceID) || !hongguoNumericID.MatchString(credential.InstallID) {
		return hongguoManjuCredential{}, false
	}
	if len(credential.CDID) < 16 || len(credential.Klink) < 16 {
		return hongguoManjuCredential{}, false
	}
	return credential, true
}

// hongguoMediaHostCandidates 返回取流可用域名，漫剧通道存在时排在最前。
// 有漫剧凭据时只保留「漫剧域 + 短剧主域」两个，避免一次失败摊到 3–4 个域上。
func (downloader *Downloader) hongguoMediaHostCandidates() []string {
	if _, ok := downloader.hongguoManjuCredential(); ok {
		return []string{hongguoManjuBaseURL, hongguoAppBaseURL}
	}
	return append([]string(nil), hongguoAppMediaHosts...)
}

// 被判重的设备身份短时间不要再用来取流，否则重试多少次都是空响应。
var hongguoIdentityPenalty struct {
	mu    sync.Mutex
	until map[string]time.Time
}

const hongguoIdentityCooldown = 2 * time.Minute

func hongguoIdentityRejected(deviceID string) bool {
	if deviceID == "" {
		return false
	}
	hongguoIdentityPenalty.mu.Lock()
	defer hongguoIdentityPenalty.mu.Unlock()
	until, found := hongguoIdentityPenalty.until[deviceID]
	if !found {
		return false
	}
	if time.Now().After(until) {
		delete(hongguoIdentityPenalty.until, deviceID)
		return false
	}
	return true
}

// hongguoIdentityReject 把身份放入短期冷却名单。
// 注意：取流空包已经不再自动调用它——空包不等于封禁，拉黑用户导入的真实身份不可逆。
// 仅在明确拿到服务端「设备不可用」结论时才应使用。
func hongguoIdentityReject(deviceID string) {
	if deviceID == "" {
		return
	}
	hongguoIdentityPenalty.mu.Lock()
	defer hongguoIdentityPenalty.mu.Unlock()
	if hongguoIdentityPenalty.until == nil {
		hongguoIdentityPenalty.until = map[string]time.Time{}
	}
	hongguoIdentityPenalty.until[deviceID] = time.Now().Add(hongguoIdentityCooldown)
}

// hongguoMediaDevice 返回当前离线可用的取流设备标识，不发起注册。
// 顺序：导入的真实身份 → 内存 → 已注册档案 → 本地生成（仅用于离线调试与探针）。
func (downloader *Downloader) hongguoMediaDevice() (string, string) {
	if deviceID, installID, ok := downloader.importedHongguoDevice(); ok && !hongguoIdentityRejected(deviceID) {
		return deviceID, installID
	}
	client := downloader.hongguoClient()
	client.mu.Lock()
	deviceID, installID := client.state.MediaDeviceID, client.state.MediaInstallID
	client.mu.Unlock()
	if hongguoNumericID.MatchString(deviceID) && hongguoNumericID.MatchString(installID) && !hongguoIdentityRejected(deviceID) {
		return deviceID, installID
	}
	if entry, ok := downloader.loadHongguoAnonymousDevice(); ok && !hongguoIdentityRejected(entry.DeviceID) {
		downloader.rememberHongguoMediaDevice(entry.DeviceID, entry.InstallID)
		return entry.DeviceID, entry.InstallID
	}
	generatedDevice, generatedInstall := hgv3NewDevice()
	downloader.rememberHongguoMediaDevice(generatedDevice, generatedInstall)
	return generatedDevice, generatedInstall
}

// 取流身份来源。匿名与本地生成的身份都不可信：它们的空包不能当作「通道被拦」的证据。
const (
	hongguoIdentityImported  = "imported"
	hongguoIdentityAnonymous = "anonymous"
	hongguoIdentityGenerated = "generated"
)

func (downloader *Downloader) hongguoIdentityLabel(deviceID, installID string) string {
	if importedID, importedInstall, ok := downloader.importedHongguoDevice(); ok &&
		importedID == deviceID && importedInstall == installID {
		return hongguoIdentityImported
	}
	if deviceID == "" {
		return hongguoIdentityGenerated
	}
	return hongguoIdentityAnonymous
}

// hongguoMediaIdentitySource 同 hongguoMediaIdentity，额外报告身份来源，供空包归因使用。
func (downloader *Downloader) hongguoMediaIdentitySource(ctx context.Context) (string, string, string, error) {
	if deviceID, installID, ok := downloader.importedHongguoDevice(); ok && !hongguoIdentityRejected(deviceID) {
		return deviceID, installID, hongguoIdentityImported, nil
	}
	client := downloader.hongguoClient()
	// 详情页会并发请求多部剧，注册只做一次，其余请求排队复用同一身份。
	client.registerMu.Lock()
	defer client.registerMu.Unlock()
	client.mu.Lock()
	deviceID, installID := client.state.MediaDeviceID, client.state.MediaInstallID
	client.mu.Unlock()
	if hongguoNumericID.MatchString(deviceID) && hongguoNumericID.MatchString(installID) && !hongguoIdentityRejected(deviceID) {
		return deviceID, installID, downloader.hongguoIdentityLabel(deviceID, installID), nil
	}
	if entry, ok := downloader.loadHongguoAnonymousDevice(); ok && !hongguoIdentityRejected(entry.DeviceID) {
		downloader.rememberHongguoMediaDevice(entry.DeviceID, entry.InstallID)
		return entry.DeviceID, entry.InstallID, hongguoIdentityAnonymous, nil
	}
	// 注册限流：超限时不再伪造本地身份。社区实测已确认「本地随机 device_id」
	// 会让取流接口稳定返回 200 + 0 字节，等于自造空包；这里宁可明确失败，
	// 也不发一个必然空包的签名请求。
	if !downloader.hongguoRegisterAllowed() {
		return "", "", "", errHongguoIdentityUnavailable
	}
	entry, err := downloader.registerHongguoDevice(ctx)
	if err != nil {
		return "", "", "", err
	}
	downloader.rememberHongguoMediaDevice(entry.DeviceID, entry.InstallID)
	return entry.DeviceID, entry.InstallID, hongguoIdentityAnonymous, nil
}

// hongguoMediaIdentity 取流用的设备身份：优先导入的真实身份，
// 其次是已注册档案，都没有时现场注册一套；注册失败才退回本地生成。
func (downloader *Downloader) hongguoMediaIdentity(ctx context.Context) (string, string, error) {
	deviceID, installID, _, err := downloader.hongguoMediaIdentitySource(ctx)
	return deviceID, installID, err
}

func (downloader *Downloader) rememberHongguoMediaDevice(deviceID, installID string) {
	client := downloader.hongguoClient()
	client.mu.Lock()
	defer client.mu.Unlock()
	client.state.MediaDeviceID, client.state.MediaInstallID = deviceID, installID
}

// resetHongguoMediaDevice 丢弃当前取流身份与注册档案，下次会重新注册一套。
// 用户导入的真实身份不受影响。
func (downloader *Downloader) resetHongguoMediaDevice() {
	downloader.rememberHongguoMediaDevice("", "")
	// 删档保留「换身份」语义；但下一轮是否真的注册由 hongguoRegisterAllowed 限流，
	// 避免反复失败时变成「同一 IP 批量注册新设备」。
	downloader.dropHongguoAnonymousDevice()
}

// 每 15 分钟最多注册 2 套新设备，避免反复失败时向网关批量注册。
// 超过上限时不再伪造本地身份（本地随机 device_id 会稳定空包），直接明确失败。
const (
	hongguoRegisterWindow = 15 * time.Minute
	hongguoRegisterMax    = 2
)

var errHongguoIdentityUnavailable = errors.New("红果设备注册过于频繁，请 15 分钟后再试；期间可切换其他站源观看")

// hongguoRegisterAvailable 只查询额度，不消耗，供「要不要丢弃旧档案」这类判断使用。
func (downloader *Downloader) hongguoRegisterAvailable() bool {
	client := downloader.hongguoClient()
	client.mu.Lock()
	defer client.mu.Unlock()
	now := time.Now()
	if client.state.RegisterWindow.IsZero() || now.Sub(client.state.RegisterWindow) > hongguoRegisterWindow {
		return true
	}
	return client.state.RegisterCount < hongguoRegisterMax
}

func (downloader *Downloader) hongguoRegisterAllowed() bool {
	client := downloader.hongguoClient()
	client.mu.Lock()
	defer client.mu.Unlock()
	now := time.Now()
	if client.state.RegisterWindow.IsZero() || now.Sub(client.state.RegisterWindow) > hongguoRegisterWindow {
		client.state.RegisterWindow = now
		client.state.RegisterCount = 0
	}
	if client.state.RegisterCount >= hongguoRegisterMax {
		return false
	}
	client.state.RegisterCount++
	return true
}

func hongguoVideoModelPayload(videoID string) ([]byte, error) {
	return hongguoVideoModelBatchPayload([]string{videoID})
}

// hongguoVideoModelBatchPayload 构造一次取多集的请求体：
// 真实 App 的 mixed_video_id_map 就是个数组（进详情页时一次预取 6 集）。
// hongguoDefaultVideoContentType 是普通短剧分集的 content_type，也是批量请求里
// mixed_video_id_map 的桶键。合集分集（1003）必须放进自己的桶，混用会回空包。
const hongguoDefaultVideoContentType = "1004"

// hongguoVideoModelBatchPayload 构造批量取流请求体（全部按普通短剧类型）。
func hongguoVideoModelBatchPayload(videoIDs []string) ([]byte, error) {
	return hongguoVideoModelBatchPayloadGrouped(videoIDs, nil)
}

// hongguoLowCostOptions 是「低成本验证」组的四个可调参数。
// 默认只把 device_level 从 3 抬到 4（对齐已验证的旧档 v04.06.04 取值），
// 其余三项做成独立 env 开关、默认关闭，方便逐项单变量对照。
// 签名常量与 medusa field21=369 不在这里，保持不动。
//
//	ZGJ_HONGGUO_DEVICE_LEVEL=3      回退旧的 device_level
//	ZGJ_HONGGUO_DR_SCENE=preload    body 顶层加 dr_scene
//	ZGJ_HONGGUO_MEDIA_PATH=preload  把 preload 路径提到主路
//	ZGJ_HONGGUO_GZIP=1              所有路径都 gzip 请求体（preload 本来就 gzip）
//	ZGJ_HONGGUO_VERSION=74532       已有开关：版本号升至 7.4.5.32
type hongguoLowCostOptions struct {
	deviceLevel   int
	drScene       string
	preferPreload bool
	gzipAll       bool
}

func hongguoLowCostFromEnv() hongguoLowCostOptions {
	opts := hongguoLowCostOptions{deviceLevel: 4}
	if raw := strings.TrimSpace(os.Getenv("ZGJ_HONGGUO_DEVICE_LEVEL")); raw != "" {
		if value, err := strconv.Atoi(raw); err == nil && value >= 0 && value <= 10 {
			opts.deviceLevel = value
		}
	}
	if raw := strings.TrimSpace(os.Getenv("ZGJ_HONGGUO_DR_SCENE")); raw != "" && raw != "0" && !strings.EqualFold(raw, "none") {
		opts.drScene = raw
	}
	opts.preferPreload = strings.EqualFold(strings.TrimSpace(os.Getenv("ZGJ_HONGGUO_MEDIA_PATH")), "preload")
	opts.gzipAll = strings.TrimSpace(os.Getenv("ZGJ_HONGGUO_GZIP")) == "1"
	return opts
}

// hongguoVideoModelBatchPayloadGrouped 按每个分集自己的 content_type 分桶。
// 服务端用「类型 + ID」查实体：合集分集若按 1004 查，查不到就返回 HTTP 200 空包，
// 与风控空包的表现完全一致，只能靠正确类型区分。
func hongguoVideoModelBatchPayloadGrouped(videoIDs []string, types map[string]string) ([]byte, error) {
	if len(videoIDs) == 0 {
		return nil, errors.New("红果取流缺少视频 ID")
	}
	ids := make([]string, 0, len(videoIDs))
	seen := make(map[string]bool, len(videoIDs))
	for _, videoID := range videoIDs {
		if seen[videoID] {
			continue
		}
		seen[videoID] = true
		ids = append(ids, videoID)
	}
	grouped := make(map[string][]string, 1)
	order := make([]string, 0, 1)
	for _, videoID := range ids {
		contentType := strings.TrimSpace(types[videoID])
		if contentType == "" {
			contentType = hongguoDefaultVideoContentType
		}
		if _, found := grouped[contentType]; !found {
			order = append(order, contentType)
		}
		grouped[contentType] = append(grouped[contentType], videoID)
	}
	mixed := make(map[string]any, len(order))
	for _, contentType := range order {
		mixed[contentType] = grouped[contentType]
	}
	opts := hongguoLowCostFromEnv()
	payload := map[string]any{
		"biz_param": map[string]any{
			"detail_page_version":       0,
			"device_level":              opts.deviceLevel,
			"disable_digg_stat":         false,
			"need_all_video_definition": true,
			"need_mp4_align":            false,
			"use_os_player":             false,
			"use_server_dns":            false,
			"video_platform":            1024,
		},
		"mixed_video_id_map": mixed,
	}
	if opts.drScene != "" {
		payload["dr_scene"] = opts.drScene
	}
	return json.Marshal(payload)
}

// hongguoAppSignedPost 用 App 完整签名通道发一次 POST，返回解析后的 JSON。
// 旧通道（version_code 73532）已被服务端拒绝，详情/取流都必须走这里。
func (downloader *Downloader) hongguoAppSignedPost(ctx context.Context, path string, payload []byte) (map[string]any, error) {
	deviceID, installID, err := downloader.hongguoMediaIdentity(ctx)
	if err != nil && deviceID == "" {
		return nil, err
	}
	return downloader.hongguoAppSignedPostAt(ctx, hongguoAppBaseURL, path, payload, deviceID, installID)
}

func (downloader *Downloader) hongguoAppSignedPostAt(ctx context.Context, baseURL, path string, payload []byte, deviceID, installID string) (map[string]any, error) {
	return downloader.hongguoAppSignedPostBody(ctx, baseURL, path, payload, nil, deviceID, installID)
}

// hongguoAppSignedPostBody 允许附加请求头：预加载接口要求 gzip 请求体。
func (downloader *Downloader) hongguoAppSignedPostBody(ctx context.Context, baseURL, path string, payload []byte, extra map[string]string, deviceID, installID string) (map[string]any, error) {
	apiURL := strings.TrimRight(baseURL, "/") + path
	var address string
	var headers map[string]string
	manju := false
	// 漫剧域名走漫剧 App 的渠道参数签名，其余域名仍按短剧 App 的身份签。
	if credential, ok := downloader.hongguoManjuCredential(); ok && baseURL == hongguoManjuBaseURL {
		address, headers = hgv3SignManjuPost(apiURL, payload, credential)
		manju = true
	} else {
		address, headers = hgv3SignAppPost(apiURL, payload, deviceID, installID)
	}
	signerBase, _ := hongguoSignerConfig()
	useSigner := signerBase != "" && !manju
	usedSigner := false
	// 配置了 ZGJ_HONGGUO_SIGNER_ALWAYS=1 时跳过内置签名，直接让签名服务签。
	if useSigner && hongguoSignerAlways() {
		if signed, signerErr := hongguoSignedHeadersViaSigner(ctx, address, payload); signerErr == nil {
			headers = mergeHongguoSignerHeaders(headers, signed)
			usedSigner = true
		}
	}
	send := func(headers map[string]string) ([]byte, int, error) {
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, address, bytes.NewReader(payload))
		if err != nil {
			return nil, 0, err
		}
		for key, value := range headers {
			request.Header.Set(key, value)
		}
		for key, value := range extra {
			request.Header.Set(key, value)
		}
		hongguoSession.apply(request)
		response, err := downloader.doPreparedCatalogRequest(request, 20*time.Second, nil)
		if err != nil {
			return nil, 0, err
		}
		defer response.Body.Close()
		hongguoSession.absorb(response)
		hongguoAbsorbServerDate(response.Header)
		content, readErr := io.ReadAll(io.LimitReader(response.Body, providerMaxBodyBytes+1))
		if readErr != nil {
			return nil, response.StatusCode, readErr
		}
		return content, response.StatusCode, nil
	}
	content, status, err := send(headers)
	if err != nil {
		return nil, err
	}
	// 内置签名被回空包：服务端换档位的典型表现。配了签名服务就用它重签一次，
	// 不加重试次数上限——整条链路对同一次调用最多多发一个请求。
	if len(content) == 0 && useSigner && !usedSigner {
		if signed, signerErr := hongguoSignedHeadersViaSigner(ctx, address, payload); signerErr == nil {
			if retryContent, retryStatus, retryErr := send(mergeHongguoSignerHeaders(headers, signed)); retryErr == nil {
				content, status = retryContent, retryStatus
				usedSigner = true
				downloader.recordDiagnostic(diagnosticEvent{
					Level:   "info",
					Event:   "hongguo_signer_fallback",
					Message: fmt.Sprintf("内置签名空包，已改用签名服务重签：接口=%s 长度=%d", path, len(content)),
				})
			}
		}
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("红果接口 HTTP %d", status)
	}
	if len(content) == 0 {
		return nil, errHongguoEmptyBody
	}
	var result map[string]any
	decoder := json.NewDecoder(bytes.NewReader(content))
	decoder.UseNumber()
	if err := decoder.Decode(&result); err != nil || result == nil {
		return nil, errors.New("红果接口返回格式异常")
	}
	if code := firstNonEmpty(mapString(result, "Code", "code"), mapString(nestedMap(result, "BaseResp"), "StatusCode")); code != "" && code != "0" {
		return nil, fmt.Errorf("红果接口暂不可用（%s）", truncate(code, 20))
	}
	return result, nil
}

// hongguoMediaBatchSize 与真实 App 进入详情页时的预取数量保持一致。
const hongguoMediaBatchSize = 6

type hongguoMediaCacheEntry struct {
	media     providerMedia
	expiresAt time.Time
}

type hongguoMediaCall struct {
	done  chan struct{}
	items map[string]providerMedia
	err   error
}

// hongguoMediaCacheLookup 返回仍未过期的取流结果。
func (downloader *Downloader) hongguoMediaCacheLookup(videoID string) (providerMedia, bool) {
	client := downloader.hongguoClient()
	client.mu.Lock()
	defer client.mu.Unlock()
	entry, ok := client.media[videoID]
	if !ok {
		return providerMedia{}, false
	}
	if !time.Now().Before(entry.expiresAt) {
		delete(client.media, videoID)
		return providerMedia{}, false
	}
	return entry.media, true
}

func (downloader *Downloader) hongguoMediaCacheStore(videoID string, media providerMedia, expiresAt time.Time) {
	client := downloader.hongguoClient()
	client.mu.Lock()
	defer client.mu.Unlock()
	if len(client.media) >= 4096 {
		client.media = map[string]hongguoMediaCacheEntry{}
	}
	client.media[videoID] = hongguoMediaCacheEntry{media: media, expiresAt: expiresAt}
}

// hongguoMediaContentTypes 从详情缓存里取出这批分集各自的 content_type。
// 详情缺失或没有类型信息时返回 nil，调用方按普通短剧类型处理，行为与旧版一致。
func (downloader *Downloader) hongguoMediaContentTypes(seriesID string, videoIDs []string) map[string]string {
	if seriesID == "" || len(videoIDs) == 0 {
		return nil
	}
	client := downloader.hongguoClient()
	client.mu.Lock()
	entry, ok := client.details[seriesID]
	client.mu.Unlock()
	if !ok || len(entry.VideoTypes) == 0 {
		return nil
	}
	types := make(map[string]string, len(videoIDs))
	for _, videoID := range videoIDs {
		if value := strings.TrimSpace(entry.VideoTypes[videoID]); value != "" {
			types[videoID] = value
		}
	}
	if len(types) == 0 {
		return nil
	}
	return types
}

// hongguoMediaBatch 从详情缓存里取同剧相邻分集，拼成一次批量请求的 ID 组。
// 按 hongguoMediaBatchSize 分桶且整桶扫描：并发下载同一部剧的多个 worker 会算出同一个桶，
// 从而合并到同一次请求上，而不是各自打一次接口。
// 详情拿不到、或该集不在详情里时退化为只请求当前这一集。
func (downloader *Downloader) hongguoMediaBatch(seriesID, videoID string) ([]string, string) {
	if seriesID == "" {
		return []string{videoID}, "vid:" + videoID
	}
	client := downloader.hongguoClient()
	client.mu.Lock()
	entry, ok := client.details[seriesID]
	client.mu.Unlock()
	if !ok || len(entry.Chapters) == 0 {
		return []string{videoID}, "vid:" + videoID
	}
	index := -1
	for position, chapter := range entry.Chapters {
		if strings.TrimPrefix(chapter.VideoURL, "hongguo-cenc://") == videoID {
			index = position
			break
		}
	}
	if index < 0 {
		return []string{videoID}, "vid:" + videoID
	}
	bucket := index / hongguoMediaBatchSize
	start := bucket * hongguoMediaBatchSize
	end := start + hongguoMediaBatchSize
	if end > len(entry.Chapters) {
		end = len(entry.Chapters)
	}
	batch := make([]string, 0, hongguoMediaBatchSize)
	for position := start; position < end; position++ {
		neighbour := strings.TrimPrefix(entry.Chapters[position].VideoURL, "hongguo-cenc://")
		if !hongguoNumericID.MatchString(neighbour) {
			continue
		}
		if _, cached := downloader.hongguoMediaCacheLookup(neighbour); cached {
			continue
		}
		batch = append(batch, neighbour)
	}
	if len(batch) == 0 {
		return []string{videoID}, "vid:" + videoID
	}
	return batch, fmt.Sprintf("%s#%d", seriesID, bucket)
}

// 取流缓存容量：满了不再整体清空。整体清空会让下一集把整桶重新拉一遍，
// 形成突发请求——正是风控诱因。改为先删过期、再按到期时间淘汰最旧的四分之一。
const hongguoMediaCacheLimit = 4096

func pruneHongguoMediaCache(client *hongguoAppClient, now time.Time) {
	for id, entry := range client.media {
		if !entry.expiresAt.IsZero() && now.After(entry.expiresAt) {
			delete(client.media, id)
		}
	}
	if len(client.media) < hongguoMediaCacheLimit {
		return
	}
	type mediaEntry struct {
		id string
		at time.Time
	}
	entries := make([]mediaEntry, 0, len(client.media))
	for id, entry := range client.media {
		entries = append(entries, mediaEntry{id: id, at: entry.expiresAt})
	}
	slices.SortFunc(entries, func(a, b mediaEntry) int { return a.at.Compare(b.at) })
	for index := 0; index < len(entries)/4; index++ {
		delete(client.media, entries[index].id)
	}
}

// resolveHongguoSignedMedia 单集取流入口：命中缓存直接返回，否则带同剧相邻集一起批量拉。
func (downloader *Downloader) resolveHongguoSignedMedia(ctx context.Context, videoID string) (providerMedia, error) {
	return downloader.resolveHongguoSignedMediaForEpisode(ctx, "", videoID)
}

func (downloader *Downloader) resolveHongguoSignedMediaForEpisode(ctx context.Context, seriesID, videoID string) (providerMedia, error) {
	if media, ok := downloader.hongguoMediaCacheLookup(videoID); ok {
		return media, nil
	}
	batch, key := downloader.hongguoMediaBatch(seriesID, videoID)
	// 同一个桶只打一次接口：并发下载的多个 worker 会落到同一个 pending 上等待。
	client := downloader.hongguoClient()
	client.mu.Lock()
	if pending, running := client.mediaPending[key]; running {
		client.mu.Unlock()
		select {
		case <-pending.done:
		case <-ctx.Done():
			return providerMedia{}, ctx.Err()
		}
		if media, ok := pending.items[videoID]; ok {
			return media, nil
		}
		if pending.err == nil {
			return providerMedia{}, errors.New("红果取流接口未返回该集播放信息")
		}
		return providerMedia{}, pending.err
	}
	call := &hongguoMediaCall{done: make(chan struct{})}
	client.mediaPending[key] = call
	client.mu.Unlock()

	items, expiresAt, err := downloader.resolveHongguoSignedMediaBatchTyped(ctx, batch, downloader.hongguoMediaContentTypes(seriesID, batch))

	client.mu.Lock()
	if err == nil {
		if len(client.media) >= hongguoMediaCacheLimit {
			pruneHongguoMediaCache(client, expiresAt)
		}
		for id, media := range items {
			client.media[id] = hongguoMediaCacheEntry{media: media, expiresAt: expiresAt}
		}
	}
	call.items, call.err = items, err
	delete(client.mediaPending, key)
	close(call.done)
	client.mu.Unlock()

	if media, ok := items[videoID]; ok {
		return media, nil
	}
	if err != nil {
		return providerMedia{}, err
	}
	return providerMedia{}, errors.New("红果取流接口未返回该集播放信息")
}

// 取流接口的请求间隔。该接口空响应（HTTP 200 + 0 字节）取决于单位时间请求量，
// 与单次带几集无关（真实 App 一次就预取 6 集）。实测 900ms 起步在风控期仍显密集，
// 交互观看改为 1.5 秒起步；连续批量（下载整部剧）自动拉长到 3 秒，并叠加 ±12% 抖动。
const (
	hongguoMediaMinInterval = 1500 * time.Millisecond
	hongguoMediaMaxInterval = 3000 * time.Millisecond
	// 长批量（整部剧下载）持续超过这个次数后进一步放慢：连续高强度请求才是风控诱因，
	// 这里用「自动放慢」代替「砍掉用户请求集数」，不改变下载语义。
	hongguoMediaSustainedInterval = 4 * time.Second
	hongguoMediaSustainedBurst    = 20
	hongguoMediaIdleReset         = 90 * time.Second
)

var hongguoMediaThrottle struct {
	mu       sync.Mutex
	last     time.Time
	interval time.Duration
	burst    int
}

// hongguoMediaNextInterval 连续请求时逐次拉长间隔；前两次保持基础间隔。
func hongguoMediaNextInterval(current time.Duration, burst int) time.Duration {
	if current < hongguoMediaMinInterval {
		current = hongguoMediaMinInterval
	}
	if burst <= 2 {
		return current
	}
	limit := hongguoMediaMaxInterval
	if burst > hongguoMediaSustainedBurst {
		limit = hongguoMediaSustainedInterval
	}
	next := time.Duration(float64(current) * 1.12)
	if next > limit {
		return limit
	}
	return next
}

// hongguoMediaJitter 在给定间隔上叠加 ±12% 抖动，去掉机器的固定节奏。
func hongguoMediaJitter(wait time.Duration) time.Duration {
	if wait <= 0 {
		return wait
	}
	span := int(wait / 8)
	if span <= 0 {
		return wait
	}
	return wait + time.Duration(hgv3RandInt(span*2)-span)
}

// hongguoMediaThrottleWait 保证两次取流请求之间的间隔不小于当前自适应间隔。
func (downloader *Downloader) hongguoMediaThrottleWait(ctx context.Context) error {
	throttle := &hongguoMediaThrottle
	throttle.mu.Lock()
	defer throttle.mu.Unlock()
	now := time.Now()
	if throttle.last.IsZero() || now.Sub(throttle.last) > hongguoMediaIdleReset {
		throttle.interval, throttle.burst = hongguoMediaMinInterval, 0
	} else {
		throttle.burst++
		throttle.interval = hongguoMediaNextInterval(throttle.interval, throttle.burst)
	}
	if !throttle.last.IsZero() {
		if wait := hongguoMediaJitter(throttle.interval - now.Sub(throttle.last)); wait > 0 {
			select {
			case <-time.After(wait):
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	throttle.last = time.Now()
	return nil
}

// resolveHongguoSignedMediaBatch 批量取流：空响应是网关级判定，累计到阈值即全局熔断，
// 冷却期内一次请求都不发，交给上层直接走公开兜底。
//
// 请求量控制（实测依据见 README）：空包响应都落在 100–600ms，是网关的快速拒绝，
// 每打一次都在给同一身份/IP 加分。所以这里不再是「4 域连发」，而是——
//   - 一轮最多两个候选域，空包过的域进入 45 秒冷却，冷却期内一个请求都不发；
//   - 冷却结束后的探测只发一个；
//   - 路径矩阵只在没有可用线路记忆时才探索。
func (downloader *Downloader) resolveHongguoSignedMediaBatch(ctx context.Context, videoIDs []string) (map[string]providerMedia, time.Time, error) {
	return downloader.resolveHongguoSignedMediaBatchTyped(ctx, videoIDs, nil)
}

// resolveHongguoSignedMediaBatchTyped 与 resolveHongguoSignedMediaBatch 相同，
// 但按每个分集自己的 content_type 分桶（合集分集不能用短剧类型）。
func (downloader *Downloader) resolveHongguoSignedMediaBatchTyped(ctx context.Context, videoIDs []string, types map[string]string) (map[string]providerMedia, time.Time, error) {
	if downloader.hongguoMediaCircuitOpen() {
		return nil, time.Time{}, errHongguoMediaCircuitOpen
	}
	payload, err := hongguoVideoModelBatchPayloadGrouped(videoIDs, types)
	if err != nil {
		return nil, time.Time{}, err
	}
	limits := hongguoMediaAttemptsPerRound
	// 熔断期内到点、或本轮已有空包征兆：只打一个请求。
	// 注意探测标记此时还没领取——claimProbe 放到下面"确认域名可用"之后，
	// 避免域名冷却/ctx 取消等提前返回把探测机会白费掉。
	if hongguoRiskBlocked() || downloader.hongguoMediaCircuitFailures() > 0 ||
		downloader.hongguoMediaCircuitProbing() || downloader.hongguoMediaCircuitProbeDue() {
		limits = 1
	}
	candidates := make([]string, 0, limits)
	for _, host := range downloader.hongguoMediaHostOrder() {
		if hongguoHostCooling(host) {
			continue
		}
		candidates = append(candidates, host)
		if len(candidates) == limits {
			break
		}
	}
	if len(candidates) == 0 {
		// 所有域名刚返回过空包：直接失败，一个请求都不发。
		// 这条不计入熔断（不是新证据），也不该让用户等 30 秒。
		return nil, time.Time{}, fmt.Errorf("%w：取流域名刚返回空包，约 %s 后再试",
			errHongguoHostsCooling, hongguoHostCooldownRemaining().Round(time.Second))
	}
	// 只有「没有线路记忆且本轮之前没失败过」时才探索备用路径，其余时候一条路径打一次。
	_, rememberedEndpoint := downloader.loadHongguoMediaEndpoint()
	identitySource := ""
	var lastErr error
	for attempt, host := range candidates {
		if attempt > 0 {
			select {
			case <-time.After(400 * time.Millisecond):
			case <-ctx.Done():
				return nil, time.Time{}, ctx.Err()
			}
		}
		if err := ctx.Err(); err != nil {
			return nil, time.Time{}, err
		}
		if err := downloader.hongguoMediaThrottleWait(ctx); err != nil {
			return nil, time.Time{}, err
		}
		deviceID, installID, source, identityErr := downloader.hongguoMediaIdentitySource(ctx)
		if identityErr != nil && deviceID == "" {
			// 没有可用身份时换域重试毫无意义，立即退出，避免空转等待。
			lastErr = identityErr
			break
		}
		identitySource = source
		// 到这里域名、身份、ctx、节流都已确认，请求真的要发出去——
		// 此刻才领取探测机会，保证"探测标记落盘"与"真实请求"严格成对，
		// 不再出现提前返回白费探测、熔断卡死一个窗口的问题。
		downloader.hongguoMediaCircuitClaimProbe()
		started := time.Now()
		explorePaths := attempt == 0 && !rememberedEndpoint
		items, expiresAt, attemptErr := downloader.resolveHongguoSignedMediaBatchOnce(ctx, host, deviceID, installID, videoIDs, payload, explorePaths)
		// 空包大多是冷启动偶发：先用同一个域补发一次（新 ticket、新随机数）再判这域不可用。
		// 只在「本轮之前没有失败记录」时补发，避免在真正的风控期多打请求。
		if errors.Is(attemptErr, errHongguoEmptyBody) && attempt == 0 && downloader.hongguoMediaCircuitFailures() == 0 && !hongguoSignerEnabled() {
			select {
			case <-time.After(hongguoEmptyRetryPause):
			case <-ctx.Done():
				return nil, time.Time{}, ctx.Err()
			}
			if downloader.hongguoMediaThrottleWait(ctx) == nil {
				retryItems, retryExpiry, retryErr := downloader.resolveHongguoSignedMediaBatchOnce(ctx, host, deviceID, installID, videoIDs, payload, false)
				if retryErr == nil {
					hongguoHostSucceed(host)
					hongguoRiskObserve(nil)
					downloader.hongguoMediaCircuitSucceed()
					return retryItems, retryExpiry, nil
				}
				attemptErr = retryErr
			}
		}
		if attemptErr == nil {
			hongguoHostSucceed(host)
			hongguoRiskObserve(nil)
			downloader.hongguoMediaCircuitSucceed()
			return items, expiresAt, nil
		}
		lastErr = attemptErr
		if !errors.Is(attemptErr, errHongguoEmptyBody) {
			break
		}
		// 空包：这个域先冷却 45 秒，本轮换下一个候选（最多一个），都不行就退避。
		hongguoHostCoolDown(host)
		downloader.recordDiagnostic(diagnosticEvent{
			Level:   "warn",
			Event:   "hongguo_media_attempt",
			Host:    hostOfAddress(host),
			Attempt: attempt + 1,
			Message: fmt.Sprintf("取流空包：身份=%s 域名=%s 集数=%d 耗时=%s",
				identitySource, hostOfAddress(host), len(videoIDs), time.Since(started).Round(100*time.Millisecond)),
		})
	}
	// 线路记忆保留：空包不代表这组域名/路径失效（整条通道都被拦），
	// 删掉只会丢掉「上次成功用的组合」这一参考信息，等 TTL 过期自然失效即可。
	hongguoRiskObserve(lastErr)
	// 连续两轮（间隔至少一次冷却，≥20 分钟）都空包，才退役匿名档案换一套新身份；
	// 用户导入的真实身份永不自动丢弃，也不会被拉黑。换之前先确认注册额度可用，
	// 否则宁可用旧身份继续退避，也不要把档案删掉变成「无身份可用」。
	if errors.Is(lastErr, errHongguoEmptyBody) && identitySource == hongguoIdentityAnonymous &&
		downloader.hongguoMediaCircuitFailures() >= 1 && downloader.hongguoRegisterAvailable() {
		downloader.resetHongguoMediaDevice()
		downloader.recordDiagnostic(diagnosticEvent{
			Level:   "warn",
			Event:   "hongguo_media_identity",
			Message: "匿名身份连续两轮空包，已退役档案，下轮重新注册（真实身份不受影响）",
		})
	}
	downloader.hongguoMediaCircuitFail(lastErr)
	if lastErr != nil && downloader.hongguoMediaCircuitOpen() {
		return nil, time.Time{}, fmt.Errorf("%w：%v", errHongguoMediaCircuitOpen, lastErr)
	}
	return nil, time.Time{}, lastErr
}

// 每轮最多尝试的取流域名数：从 4–5 个收敛到 2 个，失败时请求量直接减半。
const hongguoMediaAttemptsPerRound = 2

// 单个域名空包后进入冷却：冷却期内不再往这个域发任何签名请求。
const hongguoHostCooldown = 45 * time.Second

// 空包后的同域补发间隔：只发一次，用于滤掉冷启动偶发空包，
// 避免把一条本来可用的线路误判成「风控中」而冷却 45 秒。
const hongguoEmptyRetryPause = 900 * time.Millisecond

var hongguoHostPenalty struct {
	mu    sync.Mutex
	until map[string]time.Time
}

func hongguoHostCooling(host string) bool {
	hongguoHostPenalty.mu.Lock()
	defer hongguoHostPenalty.mu.Unlock()
	until, found := hongguoHostPenalty.until[host]
	if !found {
		return false
	}
	if time.Now().After(until) {
		delete(hongguoHostPenalty.until, host)
		return false
	}
	return true
}

func hongguoHostCoolDown(host string) {
	hongguoHostPenalty.mu.Lock()
	defer hongguoHostPenalty.mu.Unlock()
	if hongguoHostPenalty.until == nil {
		hongguoHostPenalty.until = map[string]time.Time{}
	}
	hongguoHostPenalty.until[host] = time.Now().Add(hongguoHostCooldown)
}

// hongguoHostCooldownRemaining 返回最早解除的冷却剩余时间。
func hongguoHostCooldownRemaining() time.Duration {
	hongguoHostPenalty.mu.Lock()
	defer hongguoHostPenalty.mu.Unlock()
	longest := time.Duration(0)
	for _, until := range hongguoHostPenalty.until {
		if remaining := time.Until(until); remaining > longest {
			longest = remaining
		}
	}
	return longest
}

func hongguoHostSucceed(host string) {
	hongguoHostPenalty.mu.Lock()
	defer hongguoHostPenalty.mu.Unlock()
	delete(hongguoHostPenalty.until, host)
}

// hongguoHostPenaltyReset 清空域名冷却，供测试与「用户手动重试」使用。
func hongguoHostPenaltyReset() {
	hongguoHostPenalty.mu.Lock()
	defer hongguoHostPenalty.mu.Unlock()
	hongguoHostPenalty.until = nil
}

// 取流接口路径：/v1/ 被网关拦或返回空包时依次回落；preload 需要 gzip 请求体。
type hongguoMediaPath struct {
	path string
	gzip bool
}

var hongguoMediaPaths = []hongguoMediaPath{
	{path: "/novel/player/multi_video_model/v1/"},
	{path: "/novel/player/multi_video_model/default/v1/"},
	{path: "/novel/player/multi_video_model/preload/v1", gzip: true},
}

func hongguoGzip(payload []byte) ([]byte, error) {
	var buffer bytes.Buffer
	writer := gzip.NewWriter(&buffer)
	if _, err := writer.Write(payload); err != nil {
		return nil, err
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

// resolveHongguoSignedMediaBatchOnce 打一轮取流。explorePaths 为真时依次试三条路径，
// 否则只打已知最好的一条：路径矩阵只在首次探测时才有价值。
func (downloader *Downloader) resolveHongguoSignedMediaBatchOnce(ctx context.Context, baseURL, deviceID, installID string, videoIDs []string, payload []byte, explorePaths bool) (map[string]providerMedia, time.Time, error) {
	var lastErr error
	paths := downloader.hongguoMediaPathOrder()
	if !explorePaths && len(paths) > 1 {
		paths = paths[:1]
	}
	gzipAll := hongguoLowCostFromEnv().gzipAll
	for _, variant := range paths {
		body, extra := payload, map[string]string(nil)
		if variant.gzip || gzipAll {
			compressed, err := hongguoGzip(payload)
			if err != nil {
				continue
			}
			body = compressed
			extra = map[string]string{"Content-Encoding": "gzip"}
		}
		result, err := downloader.hongguoAppSignedPostBody(ctx, baseURL, variant.path, body, extra, deviceID, installID)
		if err != nil {
			lastErr = err
			if errors.Is(err, errHongguoEmptyBody) {
				// 0 字节是通道级判定：三条路径实测同空，再试只是多送两个请求。
				// 路径轮换只在「有响应但拿不到该集数据」时才有意义（见下面的 parseErr 分支）。
				break
			}
			return nil, time.Time{}, err
		}
		items, expiresAt, parseErr := hongguoMediaItemsFromResult(result, videoIDs)
		if parseErr == nil {
			downloader.storeHongguoMediaEndpoint(baseURL, variant.path, variant.gzip)
			return items, expiresAt, nil
		}
		lastErr = parseErr
	}
	if lastErr == nil {
		lastErr = errHongguoEmptyBody
	}
	return nil, time.Time{}, lastErr
}

func hongguoMediaItemsFromResult(result map[string]any, videoIDs []string) (map[string]providerMedia, time.Time, error) {
	data := nestedMap(result, "data")
	items := make(map[string]providerMedia, len(videoIDs))
	expiresAt := time.Now().Add(10 * time.Minute)
	var lastErr error
	for _, videoID := range videoIDs {
		entry, _ := data[videoID].(map[string]any)
		if len(entry) == 0 {
			continue
		}
		model, _ := entry["video_model"].(map[string]any)
		if encoded, ok := entry["video_model"].(string); ok {
			decoder := json.NewDecoder(strings.NewReader(encoded))
			decoder.UseNumber()
			if err := decoder.Decode(&model); err != nil {
				lastErr = errors.New("红果播放信息格式异常")
				continue
			}
		}
		if len(model) == 0 {
			continue
		}
		media, err := selectHongguoAppMedia(model)
		if err != nil {
			lastErr = err
			continue
		}
		items[videoID] = media
		if expire, err := strconv.ParseInt(mapString(entry, "expire_time"), 10, 64); err == nil && expire > 0 {
			if deadline := time.Unix(expire, 0); deadline.Before(expiresAt) {
				expiresAt = deadline
			}
		}
	}
	if len(items) == 0 {
		if lastErr != nil {
			return nil, time.Time{}, lastErr
		}
		return nil, time.Time{}, errHongguoEmptyBody
	}
	return items, expiresAt, nil
}
