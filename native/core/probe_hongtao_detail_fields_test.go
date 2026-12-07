package core

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

// TestProbeHongtaoDetailFields 打印详情原始响应的全部字段，确认图片字段位于何处。
//
//	HG_PROBE_HTFIELDS=1 HG_PROBE_HTIDS=628064 go test ./core/ -run TestProbeHongtaoDetailFields -v
func TestProbeHongtaoDetailFields(t *testing.T) {
	if os.Getenv("HG_PROBE_HTFIELDS") != "1" {
		t.Skip("set HG_PROBE_HTFIELDS=1")
	}
	ids := strings.Split(os.Getenv("HG_PROBE_HTIDS"), ",")
	downloader := &Downloader{cfg: Config{dataDir: t.TempDir(), Retries: 1, PageSize: 30},
		client: &http.Client{Timeout: 25 * time.Second}, limiter: newRequestLimiter(3, 0), providerHosts: map[string]string{}}
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()

	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		data, err := downloader.hongtaoCall(ctx, "/ht/content/detail", map[string]any{"contentId": id})
		if err != nil {
			t.Logf("[%s] 失败: %v", id, err)
			continue
		}
		node := data
		encoded, _ := json.Marshal(node)
		text := string(encoded)
		t.Logf("[%s] 字段数 %d 长度 %d", id, len(node), len(text))
		if len(node) > 0 {
			keys := make([]string, 0, len(node))
			for key := range node {
				keys = append(keys, key)
			}
			t.Logf("  字段: %s", strings.Join(keys, ", "))
		}
		// 找任何像图片地址的字段
		for key, value := range node {
			text := strings.ToLower(key)
			if strings.Contains(text, "img") || strings.Contains(text, "cover") || strings.Contains(text, "pic") || strings.Contains(text, "image") {
				t.Logf("  图片字段 %s = %v", key, value)
			}
		}
		time.Sleep(300 * time.Millisecond)
	}
}
