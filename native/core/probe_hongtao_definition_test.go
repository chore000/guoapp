package core

import (
	"context"
	"net/http"
	"os"
	"testing"
	"time"
)

// TestProbeHongtaoDefinition 给详情接口加各种"清晰度"参数，看 playUrl 是否变化。
//
//	HG_PROBE_HTDEF=1 go test ./core/ -run TestProbeHongtaoDefinition -v
func TestProbeHongtaoDefinition(t *testing.T) {
	if os.Getenv("HG_PROBE_HTDEF") != "1" {
		t.Skip("set HG_PROBE_HTDEF=1")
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

	baseline := ""
	cases := []map[string]any{
		{"contentId": contentID},
		{"contentId": contentID, "definition": 1},
		{"contentId": contentID, "definition": 2},
		{"contentId": contentID, "definition": 3},
		{"contentId": contentID, "clarity": 1},
		{"contentId": contentID, "quality": 1},
		{"contentId": contentID, "hd": 1},
		{"contentId": contentID, "type": 2},
	}
	for _, payload := range cases {
		data, err := downloader.hongtaoCall(ctx, "/ht/content/detail", payload)
		if err != nil {
			t.Logf("%-40s 失败: %v", keysOf(payload), truncate(err.Error(), 50))
			continue
		}
		playURL := duanjuFindString(data, "playUrl")
		tag := keysOf(payload)
		if baseline == "" {
			baseline = playURL
			t.Logf("%-40s 基线 %s", tag, truncate(playURL, 100))
			continue
		}
		changed := "相同"
		if playURL != baseline {
			changed = "不同！"
		}
		t.Logf("%-40s %s %s", tag, changed, truncate(playURL, 100))
		time.Sleep(300 * time.Millisecond)
	}
}
