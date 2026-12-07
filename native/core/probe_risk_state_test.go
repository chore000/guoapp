package core

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestProbeRiskState 判定「当前红果取流是否处于网关风控」。
// 与其它探针不同，它使用导入的真实设备身份（默认读运行目录里的 hongguo-device.json），
// 因为只有真实身份的空包才代表风控；本地随机身份本来就必然空包。
// 判定维度：
//  1. 详情接口（video_detail）是否正常 —— 正常说明签名、身份、网络都没问题；
//  2. 取流接口（multi_video_model）是否返回 HTTP 200 + 0 字节 —— 是才叫风控；
//  3. 多集、多桶是否一致 —— 单集空包可能只是该集没有 App 线路。
func TestProbeRiskState(t *testing.T) {
	if os.Getenv("HG_RISK") != "1" {
		t.Skip("set HG_RISK=1 to run risk state probe")
	}
	series := os.Getenv("HG_RISK_SERIES")
	if series == "" {
		series = "7696063519455726617"
	}
	episodes := []int{1, 9, 20}
	if raw := os.Getenv("HG_RISK_EPS"); raw != "" {
		episodes = episodes[:0]
		for _, part := range strings.Split(raw, ",") {
			if value, err := strconv.Atoi(strings.TrimSpace(part)); err == nil && value > 0 {
				episodes = append(episodes, value)
			}
		}
	}

	deviceFile := os.Getenv("HG_RISK_DEVICE")
	if deviceFile == "" {
		deviceFile = filepath.Join(os.Getenv("APPDATA"), "真果鉴", "真果鉴", hongguoDeviceOverrideFile)
	}
	// 独立临时目录：探针产生的熔断计数不写进运行目录，避免干扰正在跑的客户端。
	// HG_RISK_DATADIR=1 时改用客户端真实数据目录，用于复现端点文件/缓存造成的差异。
	dir := t.TempDir()
	if os.Getenv("HG_RISK_DATADIR") == "1" {
		dir = filepath.Join(os.Getenv("APPDATA"), "真果鉴", "真果鉴")
	}
	content, readErr := os.ReadFile(deviceFile)
	if readErr != nil || len(content) == 0 {
		t.Fatalf("读取设备身份失败 %s: %v", deviceFile, readErr)
	}
	if err := os.WriteFile(filepath.Join(dir, hongguoDeviceOverrideFile), content, 0o600); err != nil {
		t.Fatalf("写入临时设备身份失败: %v", err)
	}

	d := &Downloader{cfg: Config{dataDir: dir, Retries: 1, PageSize: 30},
		client: &http.Client{Timeout: 40 * time.Second}, limiter: newRequestLimiter(2, 0), providerHosts: map[string]string{}}
	// 可选：换出口 IP 复测，用来区分「身份被判定」与「出口 IP 被判定」。
	if proxy := os.Getenv("HG_RISK_PROXY"); proxy != "" {
		parsed, err := url.Parse(proxy)
		if err != nil {
			t.Fatalf("代理地址无效: %v", err)
		}
		d.client.Transport = &http.Transport{Proxy: http.ProxyURL(parsed)}
		t.Logf("出口代理: %s", proxy)
	}
	deviceID, installID := d.hongguoMediaDevice()
	t.Logf("取流身份: 来源=%s device_id=%s install_id=%s", d.hongguoIdentityLabel(deviceID, installID), deviceID, installID)
	if d.hongguoIdentityLabel(deviceID, installID) != hongguoIdentityImported {
		t.Fatalf("未加载到导入身份，探针结论无效")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	started := time.Now()
	entry, err := d.hongguoAppDetail(ctx, series)
	if err != nil {
		t.Fatalf("详情接口失败（说明不是取流风控，而是签名/网络/身份问题）: %v", err)
	}
	t.Logf("详情接口正常: 剧=%s 集数=%d 耗时=%dms", entry.Drama.Title, len(entry.Chapters), time.Since(started).Milliseconds())
	if len(entry.Chapters) == 0 {
		t.Fatalf("详情接口返回 0 集，无法继续")
	}

	empty, ok := 0, 0
	for _, episode := range episodes {
		if episode > len(entry.Chapters) {
			t.Logf("第 %d 集超出范围（共 %d 集），跳过", episode, len(entry.Chapters))
			continue
		}
		chapter := entry.Chapters[episode-1]
		videoID := strings.TrimPrefix(chapter.VideoURL, "hongguo-cenc://")
		if !hongguoNumericID.MatchString(videoID) {
			t.Logf("第 %d 集没有 App 取流 id（%q），跳过", episode, chapter.VideoURL)
			continue
		}
		requestStarted := time.Now()
		media, mediaErr := d.resolveHongguoSignedMediaForEpisode(ctx, series, videoID)
		elapsed := time.Since(requestStarted).Milliseconds()
		switch {
		case mediaErr == nil:
			ok++
			t.Logf("第 %d 集 正常: quality=%d 变体=%d 耗时=%dms", episode, media.Quality, len(media.Variants), elapsed)
		case hongguoRiskFailure(mediaErr):
			empty++
			t.Logf("第 %d 集 风控: %v 耗时=%dms", episode, mediaErr, elapsed)
		default:
			t.Logf("第 %d 集 其它失败: %v 耗时=%dms", episode, mediaErr, elapsed)
		}
		time.Sleep(1200 * time.Millisecond)
	}

	t.Logf("汇总: 成功=%d 风控空包=%d 连续空包计数=%d 熔断=%v", ok, empty,
		d.hongguoMediaCircuitFailures(), d.hongguoMediaCircuitOpen())
}

// probeSignWithOptions 同 hgv3SignAppPost，但允许去掉 query 里的 ts、以及只带四个签名头。
func probeSignWithOptions(apiURL string, body []byte, deviceID, installID string, dropTS, fourHeaders bool) (string, map[string]string) {
	khronos := time.Now().Unix()
	var address, query string
	var ticket int64
	for offset := int64(0); offset < 32; offset++ {
		ticket = time.Now().UnixMilli() + offset
		pairs := hgv3DeviceQueryPairs(deviceID, installID, khronos, ticket)
		if dropTS {
			filtered := make([][2]string, 0, len(pairs))
			for _, pair := range pairs {
				if pair[0] == "ts" {
					continue
				}
				filtered = append(filtered, pair)
			}
			pairs = filtered
		}
		query = hgv3EncodeQuery(pairs)
		address = apiURL + "?" + query
		if hgv3BranchOf(address, body, uint32(khronos)) != 1 {
			break
		}
	}
	random := uint32(hgv3RandInt(1 << 16))
	headers := map[string]string{
		"User-Agent":                hgv3UserAgent,
		"Accept":                    "application/json; charset=utf-8,application/x-protobuf",
		"Content-Type":              "application/json; charset=UTF-8",
		"x-xs-from-web":             "0",
		"x-ss-req-ticket":           strconv.FormatInt(ticket, 10),
		"x-tt-request-tag":          "t=0;n=0",
		"sdk-version":               "2",
		"passport-sdk-version":      "50561",
		"x-vc-bdturing-sdk-version": "3.7.2.cn",
		"x-ss-stub":                 strings.ToUpper(fmt.Sprintf("%x", md5.Sum(body))),
		"x-gorgon":                  hgv3XGorgon([]byte(query), body, uint32(khronos), random),
		"x-khronos":                 strconv.FormatInt(khronos, 10),
		"x-ladon":                   base64.StdEncoding.EncodeToString(hgv3BE32(uint32(khronos))),
		"x-argus":                   base64.StdEncoding.EncodeToString(hgv3LE32(uint32(khronos))),
		"x-tt-dt":                   "",
	}
	if !fourHeaders {
		headers["x-helios"] = hgv3Helios(uint32(khronos), uint32(hgv3RandInt(1<<32)))
		headers["x-medusa"] = hgv3BuildMedusa(address, body, uint32(khronos), deviceID, hgv3VersionName)
	}
	return address, headers
}

// TestProbeRiskVariants 对照「签名头数量 × query 是否带 ts」，定位取流空包的可控变量。
// 走引擎自带的 uTLS(Cronet) 传输层，与正式取流路径一致。
func TestProbeRiskVariants(t *testing.T) {
	if os.Getenv("HG_RISK_AB") != "1" {
		t.Skip("set HG_RISK_AB=1 to run variant probe")
	}
	series := os.Getenv("HG_RISK_SERIES")
	if series == "" {
		series = "7696063519455726617"
	}
	episode := 9
	if raw := os.Getenv("HG_RISK_EP"); raw != "" {
		if value, err := strconv.Atoi(raw); err == nil && value > 0 {
			episode = value
		}
	}
	deviceFile := os.Getenv("HG_RISK_DEVICE")
	if deviceFile == "" {
		deviceFile = filepath.Join(os.Getenv("APPDATA"), "真果鉴", "真果鉴", hongguoDeviceOverrideFile)
	}
	dir := t.TempDir()
	content, readErr := os.ReadFile(deviceFile)
	if readErr != nil || len(content) == 0 {
		t.Fatalf("读取设备身份失败 %s: %v", deviceFile, readErr)
	}
	if err := os.WriteFile(filepath.Join(dir, hongguoDeviceOverrideFile), content, 0o600); err != nil {
		t.Fatalf("写入临时设备身份失败: %v", err)
	}
	engine, err := newNativeEngine(dir)
	if err != nil {
		t.Fatalf("引擎初始化失败: %v", err)
	}
	defer engine.downloads.close()
	d := engine.downloader

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	detail, err := d.hongguoAppDetail(ctx, series)
	if err != nil {
		t.Fatalf("详情失败: %v", err)
	}
	if episode > len(detail.Chapters) {
		t.Fatalf("第 %d 集超出范围", episode)
	}
	videoID := strings.TrimPrefix(detail.Chapters[episode-1].VideoURL, "hongguo-cenc://")
	body, err := hongguoVideoModelBatchPayload([]string{videoID})
	if err != nil {
		t.Fatalf("构造请求体失败: %v", err)
	}
	deviceID, installID := d.hongguoMediaDevice()
	t.Logf("剧=%s 第%d集 vid=%s 身份=%s", detail.Drama.Title, episode, videoID, d.hongguoIdentityLabel(deviceID, installID))

	apiURL := hongguoAppBaseURL + "/novel/player/multi_video_model/v1/"
	variants := []struct {
		name     string
		dropTS   bool
		fourHead bool
	}{
		{"A 现状：六头 + ts", false, false},
		{"B 四头 + 无 ts", true, true},
		{"C 四头 + 带 ts", false, true},
		{"D 六头 + 无 ts", true, false},
	}
	for _, item := range variants {
		address, headers := probeSignWithOptions(apiURL, body, deviceID, installID, item.dropTS, item.fourHead)
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, address, bytes.NewReader(body))
		if err != nil {
			t.Fatalf("构造请求失败: %v", err)
		}
		for key, value := range headers {
			request.Header.Set(key, value)
		}
		started := time.Now()
		response, err := d.client.Do(request)
		if err != nil {
			t.Logf("%-18s 网络错误 %v", item.name, err)
			time.Sleep(2 * time.Second)
			continue
		}
		raw, _ := io.ReadAll(io.LimitReader(response.Body, 4<<20))
		response.Body.Close()
		hasModel := bytes.Contains(raw, []byte("video_model"))
		t.Logf("%-18s http=%d 长度=%d 含video_model=%v 耗时=%dms", item.name,
			response.StatusCode, len(raw), hasModel, time.Since(started).Milliseconds())
		time.Sleep(2500 * time.Millisecond)
	}
}
