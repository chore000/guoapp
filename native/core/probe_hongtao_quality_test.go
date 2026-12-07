package core

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

// TestProbeHongtaoQuality 检查红桃视频下发的 m3u8 是否为主列表（可切清晰度），
// 并尝试常见的码率子路径，看是否还有更高清的版本。
//
//	HG_PROBE_HTQ=1 go test ./core/ -run TestProbeHongtaoQuality -v
func TestProbeHongtaoQuality(t *testing.T) {
	if os.Getenv("HG_PROBE_HTQ") != "1" {
		t.Skip("set HG_PROBE_HTQ=1 to probe hongtao quality")
	}
	downloader := &Downloader{cfg: Config{dataDir: t.TempDir(), Retries: 1, PageSize: 30},
		client: &http.Client{Timeout: 25 * time.Second}, limiter: newRequestLimiter(4, 0), providerHosts: map[string]string{}}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	found, err := downloader.searchHongtao(ctx, "妈妈")
	if err != nil || len(found) == 0 {
		t.Fatalf("搜索失败: %v", err)
	}
	detail, chapters, err := downloader.fetchHongtaoDetail(ctx, found[0].SourceID)
	if err != nil || len(chapters) == 0 {
		t.Fatalf("详情失败: %v", err)
	}
	address := chapters[0].VideoURL
	t.Logf("剧=%s 播放地址=%s", detail.Tags, address)

	body, err := downloader.fetchProviderText(ctx, address, hongtaoBaseURL+"/")
	if err != nil {
		t.Fatalf("拉取 m3u8 失败: %v", err)
	}
	isMaster := strings.Contains(body, "#EXT-X-STREAM-INF")
	t.Logf("m3u8 %d 字节  主列表=%v  分片行数=%d", len(body), isMaster,
		strings.Count(body, "#EXTINF"))

	lines := strings.Split(body, "\n")
	for index, line := range lines {
		if index >= 18 {
			break
		}
		t.Logf("  | %s", truncate(strings.TrimSpace(line), 110))
	}
	if isMaster {
		for index, line := range lines {
			if !strings.HasPrefix(strings.TrimSpace(line), "#EXT-X-STREAM-INF") {
				continue
			}
			next := ""
			if index+1 < len(lines) {
				next = strings.TrimSpace(lines[index+1])
			}
			t.Logf("  变体: %s -> %s", truncate(line, 90), truncate(next, 90))
		}
		return
	}

	// 单码率：试常见的高清子路径是否也存在。
	base := address[:strings.LastIndex(address, "/")+1]
	query := ""
	if cut := strings.Index(base, "?"); cut >= 0 {
		query = base[cut:]
		base = base[:cut]
	}
	for _, candidate := range []string{"2000k/index.m3u8", "4000k/index.m3u8", "hd/index.m3u8", "1080p/index.m3u8", "720p/index.m3u8", "index_hd.m3u8"} {
		probe := base + candidate + query
		content, err := downloader.fetchProviderText(ctx, probe, hongtaoBaseURL+"/")
		status := "OK"
		if err != nil {
			status = truncate(err.Error(), 40)
		} else {
			status = "200 " + truncate(strings.TrimSpace(content[:min(len(content), 40)]), 40)
		}
		t.Logf("  %-20s %s", candidate, status)
	}
}
