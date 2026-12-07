package core

import (
	"context"
	"os"
	"testing"
	"time"
)

// TestProbeHongguoPlayback 多剧抽样验证红果播放解析：目录 → 详情 → 取流。
//
//	HG_PROBE_HGPLAY=1 go test ./core/ -run TestProbeHongguoPlayback -v
func TestProbeHongguoPlayback(t *testing.T) {
	if os.Getenv("HG_PROBE_HGPLAY") != "1" {
		t.Skip("set HG_PROBE_HGPLAY=1 to probe hongguo playback")
	}
	engine, err := newNativeEngine(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer engine.downloads.close()
	ctx, cancel := context.WithTimeout(context.Background(), 240*time.Second)
	defer cancel()

	// 模拟真实用户的持久化熔断状态：冷却期内是否仍能拿到 360p 兜底。
	if os.Getenv("HG_PROBE_CIRCUIT") == "1" {
		engine.downloader.hongguoMediaCircuitFail(errHongguoEmptyBody)
		engine.downloader.hongguoMediaCircuitFail(errHongguoEmptyBody)
		t.Logf("已置熔断: open=%v", engine.downloader.hongguoMediaCircuitOpen())
	}

	page, err := engine.nativeCatalog(ctx, nativeInput{Source: sourceHongguo, Page: 1, Force: true})
	if err != nil {
		t.Fatalf("目录失败: %v", err)
	}
	limit := 6
	ok, failed := 0, 0
	for index, item := range page.Items {
		if index >= limit {
			break
		}
		started := time.Now()
		raw, err := engine.nativeDetail(ctx, item)
		if err != nil {
			t.Logf("#%d %-20s 详情失败: %v", index, truncate(item.Title, 20), err)
			failed++
			continue
		}
		payload, _ := raw.(map[string]any)
		chapters, _ := payload["chapters"].([]Chapter)
		if len(chapters) == 0 {
			t.Logf("#%d %-20s 无分集", index, truncate(item.Title, 20))
			failed++
			continue
		}
		media, err := engine.downloader.resolveProviderMedia(ctx, Task{
			DramaID: item.ID, DramaTitle: item.Title, Chapter: chapters[0],
			Index: 0, Total: len(chapters),
		})
		cost := time.Since(started).Round(100 * time.Millisecond)
		if err != nil {
			t.Logf("#%d %-20s %d集 取流失败(%s): %v", index, truncate(item.Title, 20), len(chapters), cost, err)
			failed++
			continue
		}
		ok++
		t.Logf("#%d %-20s %d集 取流OK(%s) q=%d 时长=%s %s", index, truncate(item.Title, 20),
			len(chapters), cost, media.Quality, media.Duration.Round(time.Second), truncate(media.URL, 70))
	}
	t.Logf("合计 成功 %d / 失败 %d", ok, failed)
}
