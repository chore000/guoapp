package core

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

type hgProbeProfile struct {
	name     string
	version  string
	ua       string
	gzipBody bool
	drop     []string
	http1    bool
}

// 真机（hongguo-7.4.1.32.apk 抓包）的查询参数画像。
var hgProbeDeviceQuery = [][2]string{
	{"device_platform", "android"}, {"os", "android"}, {"ssmix", "a"},
	{"cdid", "c2ac2f64-47d6-48d8-82e9-8017f63e632f"}, {"channel", "oppo_8662_64"},
	{"aid", "8662"}, {"app_name", "novelread"},
	{"resolution", "2560*1440"}, {"dpi", "320"},
	{"device_type", "VER-AN10"}, {"device_brand", "HONOR"}, {"language", "zh"},
	{"os_api", "28"}, {"os_version", "9"}, {"ac", "wifi"},
	{"host_abi", "arm64-v8a"}, {"dragon_device_type", "pad"},
	{"compliance_status", "0"}, {"need_personal_recommend", "1"},
	{"player_so_load", "1"}, {"is_android_pad_screen", "1"},
	{"rom_version", "PQ3A.190705.11121748 release-keys"},
}

const hgProbeUA74132 = "com.phoenix.read/74132 (Linux; U; Android 9; zh_CN; VER-AN10; Build/PQ3A.190705.11121748;tt-ok/3.12.13.20)"

func hgProbeBuild(apiURL string, body []byte, deviceID, installID string, p hgProbeProfile) (string, map[string]string, []byte) {
	khronos := time.Now().Unix()
	version := p.version
	if version == "" {
		version = hgv3VersionCode
	}
	pairs := append([][2]string{}, hgProbeDeviceQuery...)
	pairs = append(pairs,
		[2]string{"version_code", version}, [2]string{"version_name", version},
		[2]string{"manifest_version_code", version}, [2]string{"update_version_code", version},
		[2]string{"pv_player", version},
		[2]string{"iid", installID}, [2]string{"device_id", deviceID},
		[2]string{"klink_egdi", "AALwUT17a2ZzikyKS9u-1V7jX4pgodszuwmmY97sAG9T6NwZXfwIVeJ2"},
	)
	payload := body
	if p.gzipBody {
		if compressed, err := hongguoGzip(body); err == nil {
			payload = compressed
		}
	}
	ticket := time.Now().UnixMilli()
	var address, query string
	for offset := int64(0); offset < 32; offset++ {
		ticket = time.Now().UnixMilli() + offset
		all := append([][2]string{}, pairs...)
		all = append(all, [2]string{"_rticket", strconv.FormatInt(ticket, 10)})
		query = hgv3EncodeQuery(all)
		address = apiURL + "?" + query
		if hgv3BranchOf(address, payload, uint32(khronos)) != 1 {
			break
		}
	}
	ua := p.ua
	if ua == "" {
		ua = hgv3UserAgent
	}
	headers := map[string]string{
		"User-Agent":                ua,
		"Accept":                    "application/json; charset=utf-8,application/x-protobuf",
		"Accept-Encoding":           "gzip",
		"Content-Type":              "application/json; charset=utf-8",
		"x-xs-from-web":             "0",
		"x-ss-req-ticket":           strconv.FormatInt(ticket, 10),
		"x-tt-request-tag":          "t=0;n=0",
		"sdk-version":               "2",
		"passport-sdk-version":      "5051452",
		"x-vc-bdturing-sdk-version": "4.0.3.cn",
		"x-ss-stub":                 strings.ToUpper(fmt.Sprintf("%x", md5.Sum(payload))),
		"x-gorgon":                  hgv3XGorgon([]byte(query), payload, uint32(khronos), uint32(hgv3RandInt(1<<16))),
		"x-khronos":                 strconv.FormatInt(khronos, 10),
		"x-helios":                  hgv3Helios(uint32(khronos), uint32(hgv3RandInt(1<<32))),
		"x-medusa":                  hgv3BuildMedusa(address, payload, uint32(khronos), deviceID, version),
		"x-argus":                   base64.StdEncoding.EncodeToString(hgv3LE32(uint32(khronos))),
		"x-ladon":                   base64.StdEncoding.EncodeToString(hgv3BE32(uint32(khronos))),
		"x-tt-dt":                   "",
	}
	if p.gzipBody {
		headers["Content-Encoding"] = "gzip"
	}
	for _, key := range p.drop {
		delete(headers, key)
	}
	return address, headers, payload
}

func hgProbeClient(http1 bool) *http.Client {
	if !http1 {
		return &http.Client{Timeout: 25 * time.Second}
	}
	transport := &http.Transport{
		ForceAttemptHTTP2: false,
		DisableKeepAlives: true,
		TLSNextProto:      map[string]func(string, *tls.Conn) http.RoundTripper{},
	}
	return &http.Client{Timeout: 25 * time.Second, Transport: transport}
}

func withDrop(p hgProbeProfile, keys ...string) hgProbeProfile {
	p.drop = append(append([]string{}, p.drop...), keys...)
	return p
}

func withHTTP1(p hgProbeProfile) hgProbeProfile {
	p.http1 = true
	return p
}

func withGzipOff(p hgProbeProfile) hgProbeProfile {
	p.gzipBody = false
	return p
}

// TestProbeHongguoMediaIsolate 逐项隔离红果取流空响应的成因。
//
//	HG_PROBE_ISOLATE=1 go test ./core/ -run TestProbeHongguoMediaIsolate -v -timeout 900s
func TestProbeHongguoMediaIsolate(t *testing.T) {
	if os.Getenv("HG_PROBE_ISOLATE") != "1" {
		t.Skip("set HG_PROBE_ISOLATE=1 to run isolation probe")
	}
	videoID := os.Getenv("HG_PROBE_VID")
	seriesID := os.Getenv("HG_PROBE_SERIES")
	if seriesID == "" {
		seriesID = "7700153197393890366"
	}
	downloader := &Downloader{cfg: Config{dataDir: t.TempDir(), Retries: 1, PageSize: 30},
		client: &http.Client{Timeout: 30 * time.Second}, limiter: newRequestLimiter(3, 0), providerHosts: map[string]string{}}
	if videoID == "" {
		detail, err := downloader.hongguoAppDetail(context.Background(), seriesID)
		if err != nil {
			t.Fatalf("详情失败: %v", err)
		}
		videoID = strings.TrimPrefix(detail.Chapters[0].VideoURL, "hongguo-cenc://")
		t.Logf("测试剧集《%s》%d 集, 首集 video_id=%s", detail.Drama.Title, len(detail.Chapters), videoID)
	}
	deviceID, installID := "3731082099830167", "709657626161795"
	body, err := hongguoVideoModelBatchPayload([]string{videoID})
	if err != nil {
		t.Fatal(err)
	}
	detailBody, err := json.Marshal(map[string]any{"video_id": videoID, "content_type": 1,
		"biz_param": map[string]any{"need_all_video_definition": true, "video_platform": 0}})
	if err != nil {
		t.Fatal(err)
	}

	type trial struct {
		label   string
		host    string
		path    string
		body    []byte
		profile hgProbeProfile
		want    string
	}
	base := hgProbeProfile{name: "base", version: "74132", ua: hgProbeUA74132, gzipBody: true}
	// 抓包里 multi 的 original 形状：两个桶，1 与 1004。
	multiExact, _ := json.Marshal(map[string]any{
		"biz_param": map[string]any{
			"detail_page_version": 0, "device_level": 3, "disable_digg_stat": false,
			"disable_video_relate_book": false, "need_all_video_definition": true,
			"need_mp4_align": false, "use_os_player": false, "use_server_dns": false,
			"video_platform": 1024,
		},
		"dr_scene":            "preload",
		"mixed_video_id_map":  map[string]any{"1": []string{videoID}, "1004": []string{videoID}},
	})
	trials := []trial{
		{"对照:详情接口(同构造器)", hongguoAppBaseURL, "/novel/player/video_detail/v1/", detailBody, base, "应成功"},
		{"已知空包:preload/v1", hongguoAppBaseURL, "/novel/player/multi_video_model/preload/v1", multiExact, base, "基线"},
		{"新路径:player/v1 当前载荷", hongguoAppBaseURL, "/novel/player/multi_video_model/player/v1", body, base, "重点"},
		{"新路径:player/v1 抓包载荷", hongguoAppBaseURL, "/novel/player/multi_video_model/player/v1", multiExact, base, "重点"},
		{"新路径:player/v1 不gzip", hongguoAppBaseURL, "/novel/player/multi_video_model/player/v1", multiExact, withGzipOff(base), "重点"},
		{"新路径:player/v1 sinfonlinea", "https://api5-normal-sinfonlinea.fqnovel.com", "/novel/player/multi_video_model/player/v1", multiExact, base, "重点"},
	}
	for _, item := range trials {
		address, headers, payload := hgProbeBuild(item.host+item.path, item.body, deviceID, installID, item.profile)
		request, err := http.NewRequestWithContext(context.Background(), http.MethodPost, address, bytes.NewReader(payload))
		if err != nil {
			t.Fatal(err)
		}
		for key, value := range headers {
			request.Header.Set(key, value)
		}
		started := time.Now()
		response, err := hgProbeClient(item.profile.http1).Do(request)
		if err != nil {
			t.Logf("%-30s 网络错误: %v", item.label, err)
			time.Sleep(1200 * time.Millisecond)
			continue
		}
		raw, _ := io.ReadAll(io.LimitReader(response.Body, 4<<20))
		response.Body.Close()
		verdict := "空包"
		if len(raw) > 0 {
			var decoded map[string]any
			if json.Unmarshal(raw, &decoded) == nil {
				data := nestedMap(decoded, "data")
				if _, ok := data[videoID]; ok {
					verdict = "有本集播放数据"
				} else if len(data) > 0 {
					verdict = "有 data(" + strconv.Itoa(len(data)) + ")"
				} else {
					verdict = "JSON " + mapString(decoded, "code", "msg")
				}
			} else {
				verdict = "非JSON"
			}
		}
		t.Logf("%-30s HTTP %d %7dB %-18s %-8s (%s)", item.label, response.StatusCode, len(raw), verdict, item.want, time.Since(started).Round(10*time.Millisecond))
		time.Sleep(1400 * time.Millisecond)
	}
}
