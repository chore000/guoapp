package core

import (
	"bytes"
	"compress/gzip"
	"context"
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

// 真实 App 单集取流的完整请求体（抓包 23:09 直接播放时录制）。
func probeAppSinglePayload(videoID string) []byte {
	body, _ := json.Marshal(map[string]any{
		"biz_param": map[string]any{
			"detail_page_version":       0,
			"device_level":              3,
			"disable_digg_stat":         false,
			"disable_video_relate_book": false,
			"from_video_id":             "",
			"need_all_video_definition": true,
			"need_mp4_align":            false,
			"use_os_player":             false,
			"use_server_dns":            true,
			"use_server_dns_scene":      "cold_start_stage",
			"video_platform":            0,
		},
		"content_type": 1,
		"video_id":     videoID,
	})
	return body
}

// 真实 App 预取请求体的批量化版本：保留全部真实字段，只把单集换成 ID 组。
func probeAppBatchPayload(videoIDs []string) []byte {
	body, _ := json.Marshal(map[string]any{
		"biz_param": map[string]any{
			"detail_page_version":       0,
			"device_level":              3,
			"disable_digg_stat":         false,
			"disable_video_relate_book": false,
			"from_video_id":             "",
			"need_all_video_definition": true,
			"need_mp4_align":            false,
			"use_os_player":             false,
			"use_server_dns":            true,
			"use_server_dns_scene":      "cold_start_stage",
			"video_platform":            0,
		},
		"content_type":       1,
		"mixed_video_id_map": map[string]any{"1004": videoIDs},
	})
	return body
}

// probeAppScenePayload 复刻 App 真实场景请求体：dr_scene 同时出现在路径段与 body。
func probeAppScenePayload(drScene, callerScene string, videoIDs []string) []byte {
	biz := map[string]any{
		"detail_page_version":       0,
		"disable_digg_stat":         false,
		"disable_video_relate_book": false,
		"need_all_video_definition": true,
		"need_mp4_align":            false,
		"use_os_player":             false,
		"use_server_dns":            false,
		"video_platform":            1024,
	}
	if callerScene != "" {
		biz["caller_scene"] = callerScene
	}
	body, _ := json.Marshal(map[string]any{
		"biz_param":          biz,
		"dr_scene":           drScene,
		"mixed_video_id_map": map[string]any{"1004": videoIDs},
	})
	return body
}

// TestProbeLivePayloadAB 对照多种取流请求组合的真实成功率。
func TestProbeLivePayloadAB(t *testing.T) {
	if os.Getenv("HG_PROBE_PAY") != "1" {
		t.Skip("set HG_PROBE_PAY=1 to run payload A/B probe")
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

	type variant struct {
		name    string
		path    string
		payload []byte
		gzip    bool
	}
	variants := []variant{
		{name: "A 现状 /multi_video_model/v1 + 旧字段", path: "/novel/player/multi_video_model/v1/", payload: nil},
		{name: "B 真实 /video_model/v1 + 真实单集字段", path: "/novel/player/video_model/v1/", payload: probeAppSinglePayload(videoID)},
		{name: "C 真实字段 /multi_video_model/preload/v1 批量", path: "/novel/player/multi_video_model/preload/v1/", payload: probeAppBatchPayload([]string{videoID})},
		{name: "D 真实单集字段 + gzip body", path: "/novel/player/video_model/v1/", payload: probeAppSinglePayload(videoID), gzip: true},
	}
	if existing, err := hongguoVideoModelPayload(videoID); err == nil {
		variants[0].payload = existing
	}
	batchIDs := []string{videoID}
	if extra := os.Getenv("HG_PROBE_BATCH_IDS"); extra != "" {
		if parsed := strings.Split(extra, ","); len(parsed) > 0 {
			batchIDs = parsed
		}
	}
	variants = append(variants,
		variant{name: "E 下载场景 /default/v1 + caller_scene=download", path: "/novel/player/multi_video_model/default/v1/", payload: probeAppScenePayload("default", "download", batchIDs)},
		variant{name: "F 播放场景 /player/v1 + dr_scene=player", path: "/novel/player/multi_video_model/player/v1/", payload: probeAppScenePayload("player", "", batchIDs)},
		variant{name: "G 预取场景 /preload/v1 + dr_scene=preload", path: "/novel/player/multi_video_model/preload/v1/", payload: probeAppScenePayload("preload", "", batchIDs)},
	)

	for _, item := range variants {
		body := item.payload
		extra := map[string]string{}
		if item.gzip {
			var buffer bytes.Buffer
			writer := gzip.NewWriter(&buffer)
			writer.Write(body)
			writer.Close()
			body = buffer.Bytes()
			extra["Content-Encoding"] = "gzip"
		}
		success, total, lastCode := 0, 0, ""
		for round := 0; round < rounds; round++ {
			total++
			deviceID, installID := d.hongguoMediaDevice()
			address, headers := hgv3SignAppPost(hongguoAppBaseURL+item.path, body, deviceID, installID)
			request, err := http.NewRequestWithContext(ctx, http.MethodPost, address, bytes.NewReader(body))
			if err != nil {
				t.Fatalf("构造失败: %v", err)
			}
			for key, value := range headers {
				request.Header.Set(key, value)
			}
			for key, value := range extra {
				request.Header.Set(key, value)
			}
			response, err := d.doPreparedCatalogRequest(request, 20*time.Second, nil)
			if err != nil {
				lastCode = "网络错误"
				t.Logf("[%s] 第 %d 轮: %v", item.name, round+1, err)
				time.Sleep(900 * time.Millisecond)
				continue
			}
			raw, _ := io.ReadAll(io.LimitReader(response.Body, 4<<20))
			response.Body.Close()
			hasModel := bytes.Contains(raw, []byte("video_model"))
			if response.StatusCode == http.StatusOK && hasModel {
				success++
			}
			lastCode = fmt.Sprintf("http=%d 长度=%d 含video_model=%v", response.StatusCode, len(raw), hasModel)
			time.Sleep(900 * time.Millisecond)
		}
		t.Logf("%-40s 成功 %d/%d  末次: %s", item.name, success, total, lastCode)
	}
}
