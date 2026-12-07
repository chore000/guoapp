package core

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestProbeHongguoEndpointMemory(t *testing.T) {
	if os.Getenv("HG_PROBE_ENDPOINT") != "1" {
		t.Skip("set HG_PROBE_ENDPOINT=1 to verify endpoint memory")
	}
	directory := t.TempDir()
	override := `{"deviceId":"3731082099830167","installId":"709657626161795"}`
	if err := os.WriteFile(filepath.Join(directory, hongguoDeviceOverrideFile), []byte(override), 0o600); err != nil {
		t.Fatal(err)
	}
	d := &Downloader{cfg: Config{dataDir: directory, Retries: 1, PageSize: 30},
		client: &http.Client{Timeout: 40 * time.Second}, limiter: newRequestLimiter(4, 0), providerHosts: map[string]string{}}
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()

	const series = "7700153197393890366"
	detail, err := d.hongguoAppDetail(ctx, series)
	if err != nil {
		t.Fatalf("详情失败: %v", err)
	}
	videoID := strings.TrimPrefix(detail.Chapters[0].VideoURL, "hongguo-cenc://")
	for attempt := 0; attempt < 2; attempt++ {
		started := time.Now()
		media, err := d.resolveHongguoSignedMediaForEpisode(ctx, series, videoID)
		if err != nil {
			t.Fatalf("第 %d 次取流失败: %v", attempt+1, err)
		}
		entry, ok := d.loadHongguoMediaEndpoint()
		t.Logf("第 %d 次 OK %.2fs %dp | 记住线路=%v %s%s", attempt+1, time.Since(started).Seconds(), media.Quality, ok, entry.Host, entry.Path)
	}
	raw, _ := os.ReadFile(filepath.Join(directory, hongguoMediaEndpointFile))
	t.Logf("线路文件: %s", truncate(string(raw), 160))
}
