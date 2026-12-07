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
	"sort"
	"strings"
	"testing"
	"time"
)

// hgDumpMediaURLs 递归找出响应里所有像播放地址的字段，确认详情接口是否直接下发播放地址。
func hgDumpMediaURLs(value any, path string, found *[]string, depth int) {
	if depth > 14 || len(*found) > 40 {
		return
	}
	switch value := value.(type) {
	case map[string]any:
		keys := make([]string, 0, len(value))
		for key := range value {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			child := path + "." + key
			if text, ok := value[key].(string); ok {
				lower := strings.ToLower(key)
				if strings.Contains(text, "://") && (strings.Contains(lower, "url") || strings.Contains(lower, "uri") || strings.Contains(lower, "src")) {
					*found = append(*found, child+" = "+text)
				}
				continue
			}
			hgDumpMediaURLs(value[key], child, found, depth+1)
		}
	case []any:
		for index, item := range value {
			if index > 8 {
				break
			}
			hgDumpMediaURLs(item, fmt.Sprintf("%s[%d]", path, index), found, depth+1)
		}
	}
}

// TestProbeHongguoDetailDump 回放 App 现用的详情预加载接口，检查是否直接带播放地址。
//
//	HG_PROBE_DUMP=1 go test ./core/ -run TestProbeHongguoDetailDump -v
func TestProbeHongguoDetailDump(t *testing.T) {
	if os.Getenv("HG_PROBE_DUMP") != "1" {
		t.Skip("set HG_PROBE_DUMP=1 to dump the detail preload response")
	}
	seriesID := os.Getenv("HG_PROBE_SERIES")
	if seriesID == "" {
		seriesID = "7694546714295815193"
	}
	deviceID, installID := "3731082099830167", "709657626161795"
	profile := hgProbeProfile{name: "dump", version: "74132", ua: hgProbeUA74132, gzipBody: true}
	body, err := json.Marshal(map[string]any{
		"biz_param": map[string]any{
			"detail_page_version": 0, "disable_digg_stat": false, "disable_video_relate_book": false,
			"need_all_video_definition": true, "need_mp4_align": false,
			"screen_width_px": "2560", "source": 7, "use_os_player": false, "use_server_dns": false,
		},
		"dr_scene":  "preload",
		"series_id": seriesID,
	})
	if err != nil {
		t.Fatal(err)
	}
	address, headers, payload := hgProbeBuild(hongguoAppBaseURL+"/novel/player/multi_video_detail/preload/v1", body, deviceID, installID, profile)
	request, err := http.NewRequestWithContext(context.Background(), http.MethodPost, address, bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	for key, value := range headers {
		request.Header.Set(key, value)
	}
	client := &http.Client{Timeout: 40 * time.Second}
	started := time.Now()
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("请求失败: %v", err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, 12<<20))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("HTTP %d, %d 字节, 耗时 %s", response.StatusCode, len(raw), time.Since(started).Round(10*time.Millisecond))
	if len(raw) == 0 {
		t.Fatal("详情预加载也返回空包")
	}
	// 服务端按 Accept-Encoding 返回 gzip，手动设头时 Go 不会自动解压。
	if len(raw) > 2 && raw[0] == 0x1f && raw[1] == 0x8b {
		reader, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("gzip 解析失败: %v", err)
		}
		if raw, err = io.ReadAll(io.LimitReader(reader, 12<<20)); err != nil {
			t.Fatalf("gzip 解压失败: %v", err)
		}
		_ = reader.Close()
		t.Logf("解压后 %d 字节", len(raw))
	}
	var decoded map[string]any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&decoded); err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	data := nestedMap(decoded, "data")
	t.Logf("data 键数 %d: %v", len(data), func() []string {
		keys := make([]string, 0, len(data))
		for key := range data {
			keys = append(keys, key)
		}
		return keys
	}())
	var found []string
	hgDumpMediaURLs(data, "data", &found, 0)
	t.Logf("发现 %d 个疑似播放地址", len(found))
	for index, item := range found {
		if index >= 12 {
			break
		}
		t.Logf("  %s", item[:min(len(item), 220)])
	}
}
