package core

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// 抓包得到的真实设备身份（雷电内红果 7.4.1.32，同一台机器）。
const (
	probeRealDeviceID  = "3731082099830167"
	probeRealInstallID = "709657626161795"
	probeRealCDID      = "c2ac2f64-47d6-48d8-82e9-8017f63e632f"
	probeRealKlink     = "AALwUT17a2ZzikyKS9u-1V7jX4pgodszuwmmY97sAG9T6NwZXfwIVeJ2"
	probeRealROM       = "PQ3A.190705.11121748 release-keys"
)

// probeRealQueryPairs 复刻 App 真实 query（31 项，含 cdid/klink_egdi/rom_version，不含 ts）。
func probeRealQueryPairs(ticket int64) [][2]string {
	code := hgv3VersionCode
	return [][2]string{
		{"device_platform", "android"}, {"os", "android"}, {"ssmix", "a"},
		{"_rticket", strconv.FormatInt(ticket, 10)},
		{"cdid", probeRealCDID}, {"channel", "oppo_8662_64"}, {"aid", "8662"},
		{"app_name", "novelread"}, {"version_code", code}, {"version_name", hgv3VersionName},
		{"manifest_version_code", code}, {"update_version_code", code},
		{"resolution", "2560*1440"}, {"dpi", "320"}, {"device_type", "VER-AN10"},
		{"device_brand", "HONOR"}, {"language", "zh"}, {"os_api", "28"}, {"os_version", "9"},
		{"ac", "wifi"}, {"host_abi", "arm64-v8a"}, {"dragon_device_type", "pad"},
		{"pv_player", code}, {"compliance_status", "0"}, {"need_personal_recommend", "1"},
		{"player_so_load", "1"}, {"is_android_pad_screen", "1"},
		{"rom_version", probeRealROM},
		{"iid", probeRealInstallID}, {"device_id", probeRealDeviceID},
		{"klink_egdi", probeRealKlink},
	}
}

// probeSignCustom 与 hgv3SignAppPost 同构，但允许指定 query 参数。
func probeSignCustom(apiURL string, body []byte, pairs func(ticket int64) [][2]string, deviceID string) (string, map[string]string) {
	khronos := time.Now().Unix()
	var address, query string
	var ticket int64
	for offset := int64(0); offset < 32; offset++ {
		ticket = time.Now().UnixMilli() + offset
		query = hgv3EncodeQuery(pairs(ticket))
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
		"x-helios":                  hgv3Helios(uint32(khronos), uint32(hgv3RandInt(1<<32))),
		"x-medusa":                  hgv3BuildMedusa(address, body, uint32(khronos), deviceID, hgv3VersionName),
		"x-tt-dt":                   "",
	}
	return address, headers
}

// TestProbeLiveIdentity 隔离验证：真正的差距在设备身份字段还是场景参数。
func TestProbeLiveIdentity(t *testing.T) {
	if os.Getenv("HG_PROBE_ID") != "1" {
		t.Skip("set HG_PROBE_ID=1 to run identity probe")
	}
	videoID := os.Getenv("HG_PROBE_VID")
	if videoID == "" {
		videoID = "7692080772424944664"
	}
	rounds := 4
	if raw := os.Getenv("HG_PROBE_ROUNDS"); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			rounds = parsed
		}
	}
	d := &Downloader{cfg: Config{dataDir: t.TempDir(), Retries: 1, PageSize: 30},
		client: &http.Client{Timeout: 30 * time.Second}, limiter: newRequestLimiter(2, 0), providerHosts: map[string]string{}}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()

	downloadBody := probeAppScenePayload("default", "download", []string{videoID})
	plainBody, _ := hongguoVideoModelPayload(videoID)

	type variant struct {
		name    string
		path    string
		payload []byte
		pairs   func(int64) [][2]string
		device  string
	}
	ourPairs := func(ticket int64) [][2]string {
		return hgv3DeviceQueryPairs(probeRealDeviceID, probeRealInstallID, time.Now().Unix(), ticket)
	}
	variants := []variant{
		{name: "H 真实身份+真实query /default download", path: "/novel/player/multi_video_model/default/v1/", payload: downloadBody, pairs: probeRealQueryPairs, device: probeRealDeviceID},
		{name: "I 真实身份+真实query 现状body /multi", path: "/novel/player/multi_video_model/v1/", payload: plainBody, pairs: probeRealQueryPairs, device: probeRealDeviceID},
		{name: "J 真实身份+旧query(无cdid/klink) /default download", path: "/novel/player/multi_video_model/default/v1/", payload: downloadBody, pairs: ourPairs, device: probeRealDeviceID},
	}

	for _, item := range variants {
		success, total, last := 0, 0, ""
		for round := 0; round < rounds; round++ {
			total++
			address, headers := probeSignCustom(hongguoAppBaseURL+item.path, item.payload, item.pairs, item.device)
			request, err := http.NewRequestWithContext(ctx, http.MethodPost, address, bytes.NewReader(item.payload))
			if err != nil {
				t.Fatalf("构造失败: %v", err)
			}
			for key, value := range headers {
				request.Header.Set(key, value)
			}
			response, err := d.doPreparedCatalogRequest(request, 20*time.Second, nil)
			if err != nil {
				last = "网络错误"
				time.Sleep(700 * time.Millisecond)
				continue
			}
			raw, _ := io.ReadAll(io.LimitReader(response.Body, 4<<20))
			response.Body.Close()
			hasModel := bytes.Contains(raw, []byte("video_model"))
			if response.StatusCode == http.StatusOK && hasModel {
				success++
			}
			last = fmt.Sprintf("http=%d 长度=%d 含video_model=%v", response.StatusCode, len(raw), hasModel)
			time.Sleep(700 * time.Millisecond)
		}
		t.Logf("%-46s 成功 %d/%d  末次: %s", item.name, success, total, last)
	}
}
