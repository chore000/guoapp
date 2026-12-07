package core

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestProbeHongguoUnsignedMedia 验证「无签名取址」这条路，并顺带分清封锁挂在哪个维度。
//
// 背景（外部实测）：miaoxiaohu/hongguoTV 0.9.70（2026-10-28）做过对照——
// 「签名 + 现造身份 → 200 空体」「注册身份 + 无签名 → code=0 全档位」。
// 我们线上一直是「注册/导入身份 + 签名」，这一格没人测过。
//
// 三步递进，任一步成功即停（省请求）：
//   A. 无签名 + 现有身份（导入的真实身份或已注册档案）
//   B. 无签名 + 现场新注册的匿名身份（只写临时目录，不碰真实档案）
//   C. 都失败则打印结论，不再发请求
//
// 只发 2–3 个请求，不改动任何生产行为：
//
//	HG_PROBE_UNSIGNED=1 HG_PROBE_DATA="C:\Users\你\AppData\Roaming\真果鉴\真果鉴" \
//	  go test ./core/ -run TestProbeHongguoUnsignedMedia -v
func TestProbeHongguoUnsignedMedia(t *testing.T) {
	if os.Getenv("HG_PROBE_UNSIGNED") != "1" {
		t.Skip("set HG_PROBE_UNSIGNED=1 to probe the unsigned media endpoint")
	}
	dataDir := strings.TrimSpace(os.Getenv("HG_PROBE_DATA"))
	if dataDir == "" {
		t.Skip("set HG_PROBE_DATA to the app data directory (contains hongguo-device.json)")
	}
	videoID := strings.TrimSpace(os.Getenv("HG_PROBE_VID"))
	if videoID == "" {
		videoID = "7703618226889968665"
	}
	if !hongguoNumericID.MatchString(videoID) {
		t.Fatalf("视频 ID 无效: %q", videoID)
	}
	payload, err := hongguoVideoModelBatchPayload([]string{videoID})
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: newHongguoRouteTransport(http.DefaultTransport, nil), Timeout: 30 * time.Second}

	downloader := &Downloader{cfg: Config{dataDir: dataDir}}
	deviceID, installID, source := "", "", ""
	if id, iid, ok := downloader.importedHongguoDevice(); ok {
		deviceID, installID, source = id, iid, "imported"
	} else if entry, ok := downloader.loadHongguoAnonymousDevice(); ok {
		deviceID, installID, source = entry.DeviceID, entry.InstallID, "anonymous"
	}
	if deviceID == "" {
		t.Fatal("没有可用设备身份（先启动一次应用完成注册/导入）")
	}

	t.Logf("=== A. 无签名 + 现有身份（%s，device=%s…）===", source, deviceID[:min(6, len(deviceID))])
	verdictA := probeUnsignedMedia(t, client, payload, videoID, deviceID, installID, true)
	switch {
	case verdictA == "含本集数据":
		t.Log("结论：无签名可用，且与身份是否被封无关 —— 签名就是那道门。")
		return
	case verdictA == "110001":
		t.Log("A 返回 110001：站方认为这个身份「未注册」，封锁可能不在签名而在身份。")
	default:
		t.Logf("A 未拿到数据（%s），继续验证是不是「身份被判死」。", verdictA)
	}

	// B. 现场注册一套全新匿名身份，只写临时目录。
	fresh := &Downloader{
		cfg: Config{dataDir: t.TempDir()}, client: client,
		limiter: newRequestLimiter(4, 0), providerHosts: map[string]string{},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	entry, err := fresh.registerHongguoDevice(ctx)
	if err != nil {
		t.Fatalf("B 无法完成新设备注册: %v", err)
	}
	t.Logf("=== B. 无签名 + 新注册身份（device=%s）===", entry.DeviceID)
	verdictB := probeUnsignedMedia(t, client, payload, videoID, entry.DeviceID, entry.InstallID, true)
	switch {
	case verdictB == "含本集数据":
		t.Log("结论：新身份 + 无签名可用 —— 封锁挂在这个 device_id 上，换身份就能恢复。")
	case verdictB == "110001":
		t.Log("结论：新身份仍被判「未注册」，我们的注册链路可能没真正生效（对照 0.9.70 的注册参数）。")
	default:
		t.Logf("结论：新身份同样拿不到数据（%s）—— 无签名这条路当前也不通，只能等自然解封。", verdictB)
	}
}

// probeUnsignedMedia 只带 App 的普通请求头，不带任何签名头。
func probeUnsignedMedia(t *testing.T, client *http.Client, payload []byte, videoID, deviceID, installID string, keepTS bool) string {
	t.Helper()
	khronos := time.Now().Unix()
	ticket := time.Now().UnixMilli()
	pairs := hgv3DeviceQueryPairs(deviceID, installID, khronos, ticket)
	if !keepTS {
		filtered := make([][2]string, 0, len(pairs))
		for _, pair := range pairs {
			if pair[0] == "ts" {
				continue
			}
			filtered = append(filtered, pair)
		}
		pairs = filtered
	}
	address := hongguoAppBaseURL + "/novel/player/multi_video_model/v1/?" + hgv3EncodeQuery(pairs)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, address, bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("User-Agent", hgv3UserAgent)
	request.Header.Set("Accept", "application/json; charset=utf-8,application/x-protobuf")
	request.Header.Set("Content-Type", "application/json; charset=UTF-8")
	request.Header.Set("x-khronos", strconv.FormatInt(khronos, 10))
	request.Header.Set("x-ss-req-ticket", strconv.FormatInt(ticket, 10))

	started := time.Now()
	response, err := client.Do(request)
	if err != nil {
		t.Logf("  建连失败: %v", err)
		return "建连失败"
	}
	raw, _ := io.ReadAll(io.LimitReader(response.Body, 8<<20))
	response.Body.Close()
	verdict := probeVerdict(raw, videoID)
	t.Logf("  HTTP %d  %8dB  %-10s  %s", response.StatusCode, len(raw), verdict, time.Since(started).Round(10*time.Millisecond))
	if code := probeCode(raw); code != "" {
		t.Logf("  Code=%s", code)
	}
	return verdict
}

// probeVerdict 只做粗判，便于人眼扫日志。
func probeVerdict(raw []byte, videoID string) string {
	switch {
	case len(raw) == 0:
		return "空包"
	case bytes.Contains(raw, []byte(videoID)):
		return "含本集数据"
	case bytes.Contains(raw, []byte("110001")):
		return "110001"
	default:
		return "有响应无本集"
	}
}

func probeCode(raw []byte) string {
	var envelope struct {
		Code    json.Number `json:"Code"`
		CodeAlt json.Number `json:"code"`
		Message string      `json:"Message"`
	}
	if json.Unmarshal(raw, &envelope) != nil {
		return ""
	}
	code := envelope.Code.String()
	if code == "" {
		code = envelope.CodeAlt.String()
	}
	if code == "" || code == "0" {
		return ""
	}
	return code + " " + envelope.Message
}

// TestProbeHongguoShapeControl 用「未注册身份（0/0）」做对照，判断空包发生在哪一层：
//
//	站方对「无签名 + 未注册身份」的已知答复是 {"Code":110001,"Message":"未知异常"}。
//	- 拿到 110001 → 请求形状（路径/参数/请求体/头）是被接受的，空包是「对身份的决定」；
//	- 仍是 0 字节   → 连身份判定都没走到，说明是我们的请求形状被网关直接丢弃。
//
//	C1 未注册身份 + 极简头（只有 UA/Accept/Content-Type）
//	C2 新注册身份 + 极简头
//
//	HG_PROBE_SHAPE=1 HG_PROBE_DATA="...\真果鉴\真果鉴" go test ./core/ -run TestProbeHongguoShapeControl -v
func TestProbeHongguoShapeControl(t *testing.T) {
	if os.Getenv("HG_PROBE_SHAPE") != "1" {
		t.Skip("set HG_PROBE_SHAPE=1 to probe the request-shape control")
	}
	videoID := strings.TrimSpace(os.Getenv("HG_PROBE_VID"))
	if videoID == "" {
		videoID = "7703618226889968665"
	}
	payload, err := hongguoVideoModelBatchPayload([]string{videoID})
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: newHongguoRouteTransport(http.DefaultTransport, nil), Timeout: 30 * time.Second}

	keepTS := os.Getenv("HG_PROBE_NOTS") != "1"
	t.Logf("=== C1. 未注册身份(0/0) + 极简头（ts=%v）===", keepTS)
	control := probeMinimalMedia(t, client, payload, videoID, "0", "0", keepTS)
	if control == "110001" {
		t.Log("C1 返回 110001：请求形状被接受，空包是「对身份的决定」——继续验证新身份。")
	} else {
		t.Logf("C1 结果 %s：连身份判定都没走到，问题在请求形状（头/参数/UA），不在身份。", control)
		return
	}

	fresh := &Downloader{
		cfg: Config{dataDir: t.TempDir()}, client: client,
		limiter: newRequestLimiter(4, 0), providerHosts: map[string]string{},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	entry, err := fresh.registerHongguoDevice(ctx)
	if err != nil {
		t.Fatalf("新设备注册失败: %v", err)
	}
	t.Logf("=== C2. 新注册身份(%s) + 极简头 ===", entry.DeviceID)
	verdict := probeMinimalMedia(t, client, payload, videoID, entry.DeviceID, entry.InstallID, keepTS)
	if verdict == "含本集数据" {
		t.Log("结论：新身份 + 极简头可用 —— 之前空包是「多余请求头」造成的，不是身份被封。")
		return
	}
	t.Logf("结论：新身份 + 极简头仍为 %s —— 身份与头都不是变量，只剩出口 IP / 时段。", verdict)
}

// probeMinimalMedia 只带 UA / Accept / Content-Type，不带任何签名或时间戳头。
func probeMinimalMedia(t *testing.T, client *http.Client, payload []byte, videoID, deviceID, installID string, keepTS bool) string {
	t.Helper()
	khronos := time.Now().Unix()
	ticket := time.Now().UnixMilli()
	pairs := hgv3DeviceQueryPairs(deviceID, installID, khronos, ticket)
	if !keepTS {
		filtered := make([][2]string, 0, len(pairs))
		for _, pair := range pairs {
			if pair[0] == "ts" {
				continue
			}
			filtered = append(filtered, pair)
		}
		pairs = filtered
	}
	address := hongguoAppBaseURL + "/novel/player/multi_video_model/v1/?" + hgv3EncodeQuery(pairs)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, address, bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("User-Agent", hgv3UserAgent)
	request.Header.Set("Accept", "application/json; charset=utf-8,application/x-protobuf")
	request.Header.Set("Content-Type", "application/json; charset=UTF-8")

	started := time.Now()
	response, err := client.Do(request)
	if err != nil {
		t.Logf("  建连失败: %v", err)
		return "建连失败"
	}
	raw, _ := io.ReadAll(io.LimitReader(response.Body, 8<<20))
	response.Body.Close()
	verdict := probeVerdict(raw, videoID)
	t.Logf("  HTTP %d  %8dB  %-10s  %s", response.StatusCode, len(raw), verdict, time.Since(started).Round(10*time.Millisecond))
	if len(raw) > 0 && len(raw) < 400 {
		t.Logf("  原文: %s", strings.TrimSpace(string(raw)))
	} else if code := probeCode(raw); code != "" {
		t.Logf("  Code=%s", code)
	}
	return verdict
}

// TestProbeHongguoHostControl 分辨「整台主机在丢我们的请求」还是「只有取流端点在拒绝」。
//
//	H1 无签名 + 未注册身份 请求取流端点（预期 0 字节或 110001）
//	H2 无签名 + 未注册身份 请求同主机的详情端点（详情是我们已知可用的业务）
//
// 如果 H2 也 0 字节 → 网关在主机层就丢弃了我们的请求（IP / TLS / 出口问题），
// 如果 H2 有正常业务响应 → 取流端点是单独拒绝，问题在它的入参或服务端开关。
//
//	HG_PROBE_HOST=1 go test ./core/ -run TestProbeHongguoHostControl -v
func TestProbeHongguoHostControl(t *testing.T) {
	if os.Getenv("HG_PROBE_HOST") != "1" {
		t.Skip("set HG_PROBE_HOST=1 to probe the host-level control")
	}
	client := &http.Client{Transport: newHongguoRouteTransport(http.DefaultTransport, nil), Timeout: 30 * time.Second}

	mediaPayload, err := hongguoVideoModelBatchPayload([]string{"7703618226889968665"})
	if err != nil {
		t.Fatal(err)
	}
	t.Log("=== H1. 取流端点（无签名，身份 0/0）===")
	probeRawUnsigned(t, client, "/novel/player/multi_video_model/v1/", mediaPayload, "0", "0")

	seriesID := os.Getenv("HG_PROBE_SERIES")
	if seriesID == "" {
		seriesID = "7698294694886788121"
	}
	detailPayload, _ := json.Marshal(map[string]any{"series_id": seriesID})
	t.Logf("=== H2. 详情端点（无签名，身份 0/0，series=%s）===", seriesID)
	probeRawUnsigned(t, client, "/novel/player/video_detail/v1/", detailPayload, "0", "0")
}

func probeRawUnsigned(t *testing.T, client *http.Client, path string, payload []byte, deviceID, installID string) {
	t.Helper()
	khronos := time.Now().Unix()
	pairs := hgv3DeviceQueryPairs(deviceID, installID, khronos, time.Now().UnixMilli())
	filtered := make([][2]string, 0, len(pairs))
	for _, pair := range pairs {
		if pair[0] == "ts" {
			continue
		}
		filtered = append(filtered, pair)
	}
	address := hongguoAppBaseURL + path + "?" + hgv3EncodeQuery(filtered)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, address, bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("User-Agent", hgv3UserAgent)
	request.Header.Set("Accept", "application/json; charset=utf-8,application/x-protobuf")
	request.Header.Set("Content-Type", "application/json; charset=UTF-8")
	started := time.Now()
	response, err := client.Do(request)
	if err != nil {
		t.Logf("  建连失败: %v", err)
		return
	}
	raw, _ := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	response.Body.Close()
	t.Logf("  HTTP %d  %dB  %s  alpn=%s", response.StatusCode, len(raw),
		time.Since(started).Round(10*time.Millisecond), response.Proto)
	t.Logf("  头: dsa=%q timing=%q logid=%q ct=%q len=%q",
		response.Header.Get("X-Dsa-Origin-Status"), response.Header.Get("Server-Timing"),
		truncate(response.Header.Get("X-Tt-Logid"), 40), response.Header.Get("Content-Type"),
		response.Header.Get("Content-Length"))
	if len(raw) > 0 && len(raw) < 300 {
		t.Logf("  原文: %s", strings.TrimSpace(string(raw)))
	}
}

// TestProbeHongguoSignedFreshDevice 测最后一个没覆盖的组合：签名 + 全新注册身份。
//
// 之前验证过的是「签名 + 导入身份」（线上路径，会空包）和「无签名 + 新身份」（今晚实测：
// 无签名在本主机上被整体拒绝，连详情都空）。所以「签名 + 新身份」是唯一空白格：
//   - 如果通 → 说明是导入的这个 device_id 被标记，换个身份即可恢复，且能彻底摆脱对模拟器身份的依赖；
//   - 如果空 → 取流端点对我们这套请求整体拒绝，问题在入参/服务端开关，换身份也没用。
//
// 只发 2 个请求（1 次注册 + 1 次取流），身份写临时目录，不碰真实档案：
//
//	HG_PROBE_SIGNED=1 go test ./core/ -run TestProbeHongguoSignedFreshDevice -v
func TestProbeHongguoSignedFreshDevice(t *testing.T) {
	if os.Getenv("HG_PROBE_SIGNED") != "1" {
		t.Skip("set HG_PROBE_SIGNED=1 to probe signed media with a fresh device")
	}
	videoID := strings.TrimSpace(os.Getenv("HG_PROBE_VID"))
	if videoID == "" {
		videoID = "7703618226889968665"
	}
	payload, err := hongguoVideoModelBatchPayload([]string{videoID})
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: newHongguoRouteTransport(http.DefaultTransport, nil), Timeout: 30 * time.Second}
	downloader := &Downloader{
		cfg: Config{dataDir: t.TempDir()}, client: client,
		limiter: newRequestLimiter(4, 0), providerHosts: map[string]string{},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	entry, err := downloader.registerHongguoDevice(ctx)
	if err != nil {
		t.Fatalf("新设备注册失败: %v", err)
	}
	t.Logf("新身份 device=%s iid=%s", entry.DeviceID, entry.InstallID)

	address, headers := hgv3SignAppPost(hongguoAppBaseURL+"/novel/player/multi_video_model/v1/", payload, entry.DeviceID, entry.InstallID)
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, address, bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	for key, value := range headers {
		request.Header.Set(key, value)
	}
	started := time.Now()
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("建连失败: %v", err)
	}
	raw, _ := io.ReadAll(io.LimitReader(response.Body, 8<<20))
	response.Body.Close()
	t.Logf("HTTP %d  %dB  %-10s  %s", response.StatusCode, len(raw), probeVerdict(raw, videoID),
		time.Since(started).Round(10*time.Millisecond))
	t.Logf("头: dsa=%q timing=%q", response.Header.Get("X-Dsa-Origin-Status"), response.Header.Get("Server-Timing"))
	if len(raw) > 0 && len(raw) < 300 {
		t.Logf("原文: %s", strings.TrimSpace(string(raw)))
	}
	switch probeVerdict(raw, videoID) {
	case "含本集数据":
		t.Log("结论：新身份 + 签名可用 —— 导入的这个 device_id 被标记了，换身份就能恢复。")
	default:
		t.Log("结论：新身份 + 签名同样空包 —— 与身份无关，取流端点整体拒绝我们这套请求。")
	}
}

// TestProbeHongguoVersion 用「签名 + 现有身份」发一次取流，用来验证版本维度：
// 应用商店当前版本是 7.4.5.32（74532），我们一直发 74332。
// 配合 ZGJ_HONGGUO_VERSION 覆盖即可做单变量对照（只发 1 个请求）。
//
//	HG_PROBE_VERSION=1 HG_PROBE_DATA="...\真果鉴\真果鉴" ZGJ_HONGGUO_VERSION=7.4.5.32 \
//	  go test ./core/ -run TestProbeHongguoVersion -v
func TestProbeHongguoVersion(t *testing.T) {
	if os.Getenv("HG_PROBE_VERSION") != "1" {
		t.Skip("set HG_PROBE_VERSION=1 to probe the media endpoint with a chosen app version")
	}
	dataDir := strings.TrimSpace(os.Getenv("HG_PROBE_DATA"))
	if dataDir == "" {
		t.Skip("set HG_PROBE_DATA to the app data directory")
	}
	videoID := strings.TrimSpace(os.Getenv("HG_PROBE_VID"))
	if videoID == "" {
		videoID = "7703618226889968665"
	}
	downloader := &Downloader{cfg: Config{dataDir: dataDir}}
	deviceID, installID, ok := downloader.importedHongguoDevice()
	if !ok {
		entry, found := downloader.loadHongguoAnonymousDevice()
		if !found {
			t.Fatal("没有可用设备身份")
		}
		deviceID, installID = entry.DeviceID, entry.InstallID
	}
	payload, err := hongguoVideoModelBatchPayload([]string{videoID})
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: newHongguoRouteTransport(http.DefaultTransport, nil), Timeout: 30 * time.Second}
	address, headers := hgv3SignAppPost(hongguoAppBaseURL+"/novel/player/multi_video_model/v1/", payload, deviceID, installID)
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, address, bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	for key, value := range headers {
		request.Header.Set(key, value)
	}
	t.Logf("版本 code=%s name=%s", hgv3VersionCode, hgv3VersionName)
	started := time.Now()
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("建连失败: %v", err)
	}
	raw, _ := io.ReadAll(io.LimitReader(response.Body, 8<<20))
	response.Body.Close()
	t.Logf("HTTP %d  %dB  %-10s  %s  timing=%q", response.StatusCode, len(raw),
		probeVerdict(raw, videoID), time.Since(started).Round(10*time.Millisecond),
		response.Header.Get("Server-Timing"))
	if len(raw) > 0 && len(raw) < 300 {
		t.Logf("原文: %s", strings.TrimSpace(string(raw)))
	}
}

// TestProbeHongguoPlayerPath 试另一个正在被使用的取流路径：
// /novel/player/multi_video_model/player/v1（不带结尾斜杠），device_level=4。
//
// 依据：某维护中的红果 TV 客户端 2026-11-24 更新说明明确写着「主接口保持
// /novel/player/multi_video_model/player/v1，device_level 固定为 4」，
// 我们一直打的是 /v1/ 与 /default/v1/，从没试过 player/v1。
//
//	HG_PROBE_PLAYER=1 HG_PROBE_DATA="...\真果鉴\真果鉴" go test ./core/ -run TestProbeHongguoPlayerPath -v
func TestProbeHongguoPlayerPath(t *testing.T) {
	if os.Getenv("HG_PROBE_PLAYER") != "1" {
		t.Skip("set HG_PROBE_PLAYER=1 to probe the player/v1 path")
	}
	dataDir := strings.TrimSpace(os.Getenv("HG_PROBE_DATA"))
	if dataDir == "" {
		t.Skip("set HG_PROBE_DATA to the app data directory")
	}
	videoID := strings.TrimSpace(os.Getenv("HG_PROBE_VID"))
	if videoID == "" {
		videoID = "7703618226889968665"
	}
	downloader := &Downloader{cfg: Config{dataDir: dataDir}}
	deviceID, installID, ok := downloader.importedHongguoDevice()
	if !ok {
		entry, found := downloader.loadHongguoAnonymousDevice()
		if !found {
			t.Fatal("没有可用设备身份")
		}
		deviceID, installID = entry.DeviceID, entry.InstallID
	}
	payload, err := json.Marshal(map[string]any{
		"biz_param": map[string]any{
			"detail_page_version": 0, "device_level": 4, "disable_digg_stat": false,
			"need_all_video_definition": true, "need_mp4_align": false,
			"use_os_player": false, "use_server_dns": false, "video_platform": 1024,
		},
		"mixed_video_id_map": map[string]any{"1004": []string{videoID}},
	})
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: newHongguoRouteTransport(http.DefaultTransport, nil), Timeout: 30 * time.Second}
	for _, path := range []string{
		"/novel/player/multi_video_model/player/v1",
		"/novel/player/multi_video_model/player/v1/",
	} {
		address, headers := hgv3SignAppPost(hongguoAppBaseURL+path, payload, deviceID, installID)
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, address, bytes.NewReader(payload))
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		for key, value := range headers {
			request.Header.Set(key, value)
		}
		started := time.Now()
		response, err := client.Do(request)
		if err != nil {
			cancel()
			t.Logf("  %-52s 建连失败: %v", path, err)
			continue
		}
		raw, _ := io.ReadAll(io.LimitReader(response.Body, 8<<20))
		response.Body.Close()
		cancel()
		t.Logf("  %-52s HTTP %d %8dB %-10s %s", path, response.StatusCode, len(raw),
			probeVerdict(raw, videoID), time.Since(started).Round(10*time.Millisecond))
		if verdict := probeVerdict(raw, videoID); verdict == "含本集数据" {
			t.Log("结论：player/v1 + device_level=4 可用 —— 换路径就能恢复。")
			return
		}
		time.Sleep(1500 * time.Millisecond)
	}
	t.Log("结论：player/v1 也空包，路径不是变量（下一步只能查签名版本，如 Medusa v5）。")
}

// TestProbeHongguoReadingHost 验证官方 App 实际使用的取流入口：
// 主机 reading.snssdk.com + 路径 /novel/player/video_model/v1/。
//
// 依据：7.4.5.32 的 logcat 里写得很清楚——
//	FeatureInterceptor: host: reading.snssdk.com, path: /novel/player/video_model/v1/
// 而我们一直打 api5-*.fqnovel.com + multi_video_model/*，从没试过这个组合。
//
//	HG_PROBE_READING=1 HG_PROBE_DATA="...\真果鉴\真果鉴" go test ./core/ -run TestProbeHongguoReadingHost -v
func TestProbeHongguoReadingHost(t *testing.T) {
	if os.Getenv("HG_PROBE_READING") != "1" {
		t.Skip("set HG_PROBE_READING=1 to probe reading.snssdk.com")
	}
	dataDir := strings.TrimSpace(os.Getenv("HG_PROBE_DATA"))
	videoID := strings.TrimSpace(os.Getenv("HG_PROBE_VID"))
	if videoID == "" {
		videoID = "7703618226889968665"
	}
	downloader := &Downloader{cfg: Config{dataDir: dataDir}}
	deviceID, installID, ok := downloader.importedHongguoDevice()
	if !ok {
		entry, found := downloader.loadHongguoAnonymousDevice()
		if !found {
			t.Fatal("没有可用设备身份")
		}
		deviceID, installID = entry.DeviceID, entry.InstallID
	}
	client := &http.Client{Transport: newHongguoRouteTransport(http.DefaultTransport, nil), Timeout: 30 * time.Second}

	mixedBody, _ := hongguoVideoModelBatchPayload([]string{videoID})
	singleBody, _ := json.Marshal(map[string]any{"video_id": videoID})

	for _, variant := range []struct {
		name string
		body []byte
	}{
		{name: "mixed_video_id_map", body: mixedBody},
		{name: "video_id 单集", body: singleBody},
	} {
		address, headers := hgv3SignAppPost("https://reading.snssdk.com/novel/player/video_model/v1/", variant.body, deviceID, installID)
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, address, bytes.NewReader(variant.body))
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		for key, value := range headers {
			request.Header.Set(key, value)
		}
		started := time.Now()
		response, err := client.Do(request)
		if err != nil {
			cancel()
			t.Logf("  %-18s 建连失败: %v", variant.name, err)
			continue
		}
		raw, _ := io.ReadAll(io.LimitReader(response.Body, 8<<20))
		response.Body.Close()
		cancel()
		verdict := probeVerdict(raw, videoID)
		t.Logf("  %-18s HTTP %d %8dB %-10s %s timing=%q", variant.name, response.StatusCode, len(raw),
			verdict, time.Since(started).Round(10*time.Millisecond), truncate(response.Header.Get("Server-Timing"), 60))
		if len(raw) > 0 && len(raw) < 300 {
			t.Logf("  原文: %s", strings.TrimSpace(string(raw)))
		}
		if verdict == "含本集数据" {
			t.Log("结论：reading.snssdk.com + video_model/v1 可用 —— 换域名就能恢复。")
			return
		}
		time.Sleep(2500 * time.Millisecond)
	}
	t.Log("结论：reading.snssdk.com 也空包，域名不是变量。")
}
