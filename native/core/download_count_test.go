package core

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// downloadCountTransport 统计下载场景下各类请求的真实次数。
type downloadCountTransport struct {
	inner  http.RoundTripper
	mu     sync.Mutex
	media  int
	detail int
	cdn    int
	other  int
}

func (transport *downloadCountTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	host, path := request.URL.Host, request.URL.Path
	transport.mu.Lock()
	switch {
	case strings.Contains(path, "multi_video_model"):
		transport.media++
	case strings.Contains(path, "video_detail"):
		transport.detail++
	case strings.Contains(host, "qznovelvod"):
		transport.cdn++
	default:
		transport.other++
	}
	transport.mu.Unlock()
	return transport.inner.RoundTrip(request)
}

func (transport *downloadCountTransport) snapshot() (media, detail, cdn, other int) {
	transport.mu.Lock()
	defer transport.mu.Unlock()
	return transport.media, transport.detail, transport.cdn, transport.other
}

// TestDownloadBatchRequestCount 验证下载场景下批量预取真实生效：
// 连续 N 集经下载队列下载，取流接口请求次数应远小于 N。
func TestDownloadBatchRequestCount(t *testing.T) {
	if os.Getenv("HG_DL_COUNT") != "1" {
		t.Skip("set HG_DL_COUNT=1 to run download request count probe")
	}
	series := os.Getenv("HG_DL_SERIES")
	if series == "" {
		series = "7696063519455726617"
	}
	first, last := 17, 22
	if value := os.Getenv("HG_DL_FIRST"); value != "" {
		if parsed, err := strconv.Atoi(value); err == nil && parsed > 0 {
			first = parsed
		}
	}
	if value := os.Getenv("HG_DL_LAST"); value != "" {
		if parsed, err := strconv.Atoi(value); err == nil && parsed >= first {
			last = parsed
		}
	}

	// 独立临时目录：队列为空，避免历史排队任务干扰计数。
	directory := t.TempDir()
	// 可选：把导入的设备身份带进临时目录，验证真实身份下的下载表现。
	if source := os.Getenv("HG_DEVICE_FILE"); source != "" {
		if content, readErr := os.ReadFile(source); readErr == nil {
			os.WriteFile(filepath.Join(directory, hongguoDeviceOverrideFile), content, 0o600)
		}
	}
	engine, err := newNativeEngine(directory)
	if err != nil {
		t.Fatalf("引擎初始化失败: %v", err)
	}
	defer engine.downloads.close()
	counter := &downloadCountTransport{inner: engine.downloader.client.Transport}
	engine.downloader.client.Transport = counter

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	detail, err := engine.downloader.hongguoAppDetail(ctx, series)
	if err != nil {
		t.Fatalf("详情失败: %v", err)
	}
	t.Logf("目标：《%s》共 %d 集", detail.Drama.Title, len(detail.Chapters))
	if last > len(detail.Chapters) {
		last = len(detail.Chapters)
	}

	raw, err := json.Marshal(detail.Drama)
	if err != nil {
		t.Fatal(err)
	}
	var drama nativeDrama
	if err := json.Unmarshal(raw, &drama); err != nil {
		t.Fatal(err)
	}
	entries := make([]nativeDownloadEpisode, 0, last-first+1)
	for index := first; index <= last; index++ {
		entries = append(entries, nativeDownloadEpisode{Chapter: detail.Chapters[index-1], Index: index})
	}
	if _, err := engine.downloads.enqueueContext(ctx, nativeInput{
		Drama: drama, Entries: entries, Quality: 1080, Force: true,
	}); err != nil {
		t.Fatalf("入队失败: %v", err)
	}
	mediaBefore, _, _, _ := counter.snapshot()
	t.Logf("已入队第 %d-%d 集（共 %d 集），入队时取流请求 %d 次", first, last, len(entries), mediaBefore)

	total := last - first + 1
	deadline := time.Now().Add(25 * time.Minute)
	for time.Now().Before(deadline) {
		snapshot, err := engine.downloads.snapshot()
		if err != nil {
			t.Fatalf("读取队列失败: %v", err)
		}
		done, failed := 0, 0
		for _, job := range snapshot {
			if job.Index < first || job.Index > last || job.Drama.ID != drama.ID {
				continue
			}
			switch job.State {
			case "completed":
				done++
			case "failed":
				failed++
			}
		}
		if done+failed >= total {
			break
		}
		time.Sleep(2 * time.Second)
	}

	snapshot, _ := engine.downloads.snapshot()
	for _, job := range snapshot {
		if job.Index < first || job.Index > last || job.Drama.ID != drama.ID {
			continue
		}
		t.Logf("第 %2d 集 -> %-9s %5dMB %4dp %s", job.Index, job.State, job.Bytes/1024/1024, job.ActualQuality, job.Error)
	}
	media, detailCount, cdn, other := counter.snapshot()
	t.Logf("取流请求 %d 次 / 详情请求 %d 次 / CDN 请求 %d 次 / 其他 %d 次，共下载 %d 集",
		media, detailCount, cdn, other, total)
	if media >= total {
		t.Logf("结论：批量预取未生效（取流请求 %d 次 >= 集数 %d）", media, total)
	} else {
		t.Logf("结论：批量预取生效（取流请求 %d 次 < 集数 %d，节省 %d 次）",
			media, total, total-media)
	}
}
