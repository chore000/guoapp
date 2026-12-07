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

// TestProbeHongtaoDownloadURL 检查 /ht/content/getDownUrl 是否给出更高清的下载地址。
//
//	HG_PROBE_HTDOWN=1 go test ./core/ -run TestProbeHongtaoDownloadURL -v
func TestProbeHongtaoDownloadURL(t *testing.T) {
	if os.Getenv("HG_PROBE_HTDOWN") != "1" {
		t.Skip("set HG_PROBE_HTDOWN=1 to probe hongtao download url")
	}
	downloader := &Downloader{cfg: Config{dataDir: t.TempDir(), Retries: 1, PageSize: 30},
		client: &http.Client{Timeout: 25 * time.Second}, limiter: newRequestLimiter(4, 0), providerHosts: map[string]string{}}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	found, err := downloader.searchHongtao(ctx, "妈妈")
	if err != nil || len(found) == 0 {
		t.Fatalf("搜索失败: %v", err)
	}
	contentID := found[0].SourceID
	t.Logf("样本 contentId=%s", contentID)

	for _, endpoint := range []string{
		"/ht/content/getDownUrl",
		"/ht/content/queryBuyVideo",
	} {
		for _, payload := range []map[string]any{
			{"contentId": contentID},
			{"contentId": contentID, "definition": 2},
			{"contentId": contentID, "quality": 2},
			{"id": contentID},
		} {
			data, err := downloader.hongtaoCall(ctx, endpoint, payload)
			if err != nil {
				t.Logf("%-28s %-32s 失败: %v", endpoint, keysOf(payload), truncate(err.Error(), 60))
				continue
			}
			encoded, _ := json.Marshal(data)
			text := string(encoded)
			hint := ""
			if strings.Contains(text, "m3u8") {
				hint = " [含 m3u8]"
			}
			if strings.Contains(text, "mp4") {
				hint += " [含 mp4]"
			}
			t.Logf("%-28s %-32s %s%s", endpoint, keysOf(payload), truncate(text, 240), hint)
			break
		}
	}
}

func keysOf(payload map[string]any) string {
	keys := make([]string, 0, len(payload))
	for key := range payload {
		keys = append(keys, key)
	}
	return strings.Join(keys, ",")
}
