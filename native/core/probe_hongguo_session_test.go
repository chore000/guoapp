package core

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

// TestProbeHongguoSessionReplay 用我们自己的签名 + 真机登录后的会话 cookie 重放取流，
// 验证「会话是不是唯一的缺失项」。
//
//	HG_PROBE_HGSESSION=1 HG_COOKIE_FILE=D:\dev\_hg_cookie.txt go test ./core/ -run TestProbeHongguoSessionReplay -v
func TestProbeHongguoSessionReplay(t *testing.T) {
	if os.Getenv("HG_PROBE_HGSESSION") != "1" {
		t.Skip("set HG_PROBE_HGSESSION=1")
	}
	cookieFile := os.Getenv("HG_COOKIE_FILE")
	if cookieFile == "" {
		cookieFile = `D:\dev\_hg_cookie.txt`
	}
	raw, err := os.ReadFile(cookieFile)
	if err != nil {
		t.Fatalf("读取 cookie 失败: %v", err)
	}
	cookie := strings.TrimSpace(string(raw))
	if cookie == "" {
		t.Fatal("cookie 为空")
	}
	videoID := os.Getenv("HG_PROBE_VID")
	if videoID == "" {
		videoID = "7703143686363679768"
	}
	deviceID, installID := "3731082099830167", "709657626161795"

	// 请求体照抄真机：单集、content_type=1、video_platform=0、冷启动 DNS 场景。
	body, err := json.Marshal(map[string]any{
		"biz_param": map[string]any{
			"detail_page_version": 0, "device_level": 3, "disable_digg_stat": false,
			"disable_video_relate_book": false, "from_video_id": "",
			"need_all_video_definition": true, "need_mp4_align": false,
			"use_os_player": false, "use_server_dns": true, "use_server_dns_scene": "cold_start_stage",
			"video_platform": 0,
		},
		"content_type": 1, "video_id": videoID,
	})
	if err != nil {
		t.Fatal(err)
	}
	profile := hgProbeProfile{name: "session", version: "74132", ua: hgProbeUA74132, gzipBody: true}
	client := &http.Client{Timeout: 25 * time.Second}

	paths := []string{"/novel/player/video_model/v1/", "/novel/player/multi_video_model/preload/v1"}
	for _, path := range paths {
		address, headers, payload := hgProbeBuild(hongguoAppBaseURL+path, body, deviceID, installID, profile)
		headers["cookie"] = cookie
		request, err := http.NewRequestWithContext(context.Background(), http.MethodPost, address, bytes.NewReader(payload))
		if err != nil {
			t.Fatal(err)
		}
		for key, value := range headers {
			request.Header.Set(key, value)
		}
		started := time.Now()
		response, err := client.Do(request)
		if err != nil {
			t.Logf("%-42s 网络错误: %v", path, err)
			continue
		}
		data, _ := io.ReadAll(io.LimitReader(response.Body, 4<<20))
		response.Body.Close()
		verdict := "空包"
		if len(data) > 0 {
			verdict = "有响应"
			if strings.Contains(string(data), "main_url") {
				verdict = "含播放地址"
			}
		}
		t.Logf("%-42s HTTP %d %7dB %-12s (%s)", path, response.StatusCode, len(data), verdict,
			time.Since(started).Round(10*time.Millisecond))
		if strings.Contains(string(data), "main_url") && path == paths[0] {
			var decoded map[string]any
			if json.Unmarshal(data, &decoded) == nil {
				nested := nestedMap(decoded, "data")
				t.Logf("  video_height=%v expire=%v", nested["video_height"], nested["expire_time"])
			}
		}
		time.Sleep(1200 * time.Millisecond)
	}
}
