package core

import (
	"context"
	"io"
	"net/http"
	"os"
	"testing"
	"time"
)

// TestProbeHongguoStreamPath 走播放器真正使用的链路：解析 → 本地流服务器 → 取字节。
//
//	HG_PROBE_HGSTREAM=1 go test ./core/ -run TestProbeHongguoStreamPath -v
func TestProbeHongguoStreamPath(t *testing.T) {
	if os.Getenv("HG_PROBE_HGSTREAM") != "1" {
		t.Skip("set HG_PROBE_HGSTREAM=1")
	}
	engine, err := newNativeEngine(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer engine.downloads.close()
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()

	page, err := engine.nativeCatalog(ctx, nativeInput{Source: sourceHongguo, Page: 1, Force: true})
	if err != nil {
		t.Fatalf("目录失败: %v", err)
	}
	item := page.Items[0]
	raw, err := engine.nativeDetail(ctx, item)
	if err != nil {
		t.Fatalf("详情失败: %v", err)
	}
	payload, _ := raw.(map[string]any)
	chapters, _ := payload["chapters"].([]Chapter)
	if len(chapters) == 0 {
		t.Fatal("无分集")
	}

	media, err := engine.downloader.resolveProviderMedia(ctx, Task{
		DramaID: item.ID, DramaTitle: item.Title, Chapter: chapters[0], Index: 0, Total: len(chapters),
	})
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	t.Logf("上游媒体: q=%d url=%s", media.Quality, truncate(media.URL, 90))

	choice := nativePlaybackChoices(media, 0)
	plan, err := engine.nativeOpenPlayback(ctx, choice)
	if err != nil {
		t.Fatalf("生成本地播放计划失败: %v", err)
	}
	t.Logf("本地播放地址: %s", plan.URL)
	defer engine.nativeReleasePlayback(plan.Session)

	client := &http.Client{Timeout: 20 * time.Second}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, plan.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Range", "bytes=0-2047")
	started := time.Now()
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("本地流服务器取流失败: %v", err)
	}
	raw2, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
	response.Body.Close()
	verdict := "无数据"
	if len(raw2) > 0 {
		verdict = "有数据"
	}
	t.Logf("本地流: HTTP %d %7dB type=%s %s (%s)", response.StatusCode, len(raw2),
		response.Header.Get("Content-Type"), verdict, time.Since(started).Round(10*time.Millisecond))
	if len(raw2) == 0 {
		t.Fatal("本地流服务器没有返回任何字节")
	}
}
