package core

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"testing"
	"time"
)

// TestProbeHongguoSelectorPanel 拉取红果分类筛选面板，确认可用的排序/题材/状态维度。
// 仅当 HG_PROBE_RANK=1 时运行（联网）。
func TestProbeHongguoSelectorPanel(t *testing.T) {
	if os.Getenv("HG_PROBE_RANK") != "1" {
		t.Skip("set HG_PROBE_RANK=1 to run live probe")
	}
	d := &Downloader{cfg: Config{dataDir: t.TempDir(), Retries: 1, PageSize: 30}, client: &http.Client{Timeout: 30 * time.Second}, limiter: newRequestLimiter(3, 0), providerHosts: map[string]string{}}
	payloads := map[string]map[string]any{}
	for _, panel := range []bool{false, true} {
		payloads[map[bool]string{false: "A-panel-false", true: "B-panel-true"}[panel]] = map[string]any{
			"req_scene": "default", "offset": 0, "limit": 18,
			"req_type": "only_content", "need_selector_panel": panel, "client_req_type": 3,
			"session_id": "", "filter_ids": "",
			"select_items": map[string]any{
				"genre": []string{"short_play"}, "sort": []string{"online_time"}, "gender": []string{},
				"category_dim_theme": []string{}, "category_dim_role": []string{}, "category_dim_epoch": []string{},
				"online_time": []string{}, "creation_status": []string{},
			},
		}
	}
	for name, payload := range payloads {
		probeOnce(t, d, name, payload)
		time.Sleep(2 * time.Second)
	}
}

func probeOnce(t *testing.T, d *Downloader, name string, payload map[string]any) {
	t.Helper()
	for round := 0; round < 4; round++ {
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		result, err := d.hongguoAppRequest(ctx, http.MethodPost, "/reading/distribution/category/landpage/v/", nil, payload)
		cancel()
		if err != nil {
			t.Logf("[%s] round %d 失败: %v", name, round, err)
			time.Sleep(2 * time.Second)
			continue
		}
		raw, _ := json.Marshal(result)
		t.Logf("[%s] round %d OK 响应长度 %d", name, round, len(raw))
		keys := make([]string, 0, len(result))
		for key := range result {
			keys = append(keys, key)
		}
		t.Logf("[%s] 顶层字段: %v", name, keys)
		if data, ok := result["data"].(map[string]any); ok {
			sub := make([]string, 0, len(data))
			for key := range data {
				sub = append(sub, key)
			}
			t.Logf("[%s] data 字段: %v", name, sub)
			if panel, ok := data["selector_panel"]; ok {
				out, _ := json.MarshalIndent(panel, "", " ")
				t.Logf("[%s] selector_panel:\n%s", name, truncate(string(out), 12000))
			}
		}
		return
	}
	t.Logf("[%s] 连续 4 轮均失败", name)
}
