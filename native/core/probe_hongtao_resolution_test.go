package core

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

// TestProbeHongtaoPlayURLs 打印多部剧的首集播放地址，供外部量分辨率。
//
//	HG_PROBE_HTPLAYURLS=1 go test ./core/ -run TestProbeHongtaoPlayURLs -v
func TestProbeHongtaoPlayURLs(t *testing.T) {
	if os.Getenv("HG_PROBE_HTPLAYURLS") != "1" {
		t.Skip("set HG_PROBE_HTPLAYURLS=1")
	}
	downloader := &Downloader{cfg: Config{dataDir: t.TempDir(), Retries: 1, PageSize: 30},
		client: &http.Client{Timeout: 25 * time.Second}, limiter: newRequestLimiter(4, 0), providerHosts: map[string]string{}}
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()

	items, _, err := downloader.fetchHongtaoCatalogPage(ctx, 1, "")
	if err != nil {
		t.Fatalf("目录失败: %v", err)
	}
	count := 0
	for _, item := range items {
		if count >= 4 {
			break
		}
		detail, chapters, err := downloader.fetchHongtaoDetail(ctx, item.SourceID)
		if err != nil || len(chapters) == 0 {
			continue
		}
		count++
		t.Logf("PLAYURL|unlockType=%d|buyPrice=%.2f|tags=%s|%s",
			detail.UnlockType, detail.BuyPrice, strings.Join(detail.Tags, ","), chapters[0].VideoURL)
		time.Sleep(300 * time.Millisecond)
	}
}
