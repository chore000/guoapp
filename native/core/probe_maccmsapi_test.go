package core

import (
	"context"
	"os"
	"testing"
	"time"
)

// 联网探针：HG_PROBE_MACCMS=1 go test -run TestProbeMaccmsAPI -v
func TestProbeMaccmsAPI(t *testing.T) {
	if os.Getenv("HG_PROBE_MACCMS") == "" {
		t.Skip("设置 HG_PROBE_MACCMS=1 才会联网")
	}
	previous := buildAllSources
	buildAllSources = "true"
	defer func() { buildAllSources = previous }()
	engine, err := newNativeEngine(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer engine.downloads.close()
	d := engine.downloader
	for _, source := range []string{sourceLiangzi, sourceBaofeng, sourceWujin} {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		started := time.Now()
		categories, err := d.fetchMaccmsAPICategories(ctx, source)
		if err != nil {
			t.Logf("%s 分类失败: %v", duanjuSourceName(source), err)
			cancel()
			continue
		}
		items, hasMore, err := d.fetchMaccmsAPICatalogPage(ctx, source, 1, "")
		if err != nil {
			t.Logf("%s 目录失败: %v", duanjuSourceName(source), err)
			cancel()
			continue
		}
		t.Logf("%s 分类=%v 首页=%d 条 hasMore=%v %dms",
			duanjuSourceName(source), categories, len(items), hasMore, time.Since(started).Milliseconds())
		t.Logf("   首条: %s | %s | %s", items[0].Title, items[0].Remark, items[0].Cover)
		_, chapters, err := d.fetchMaccmsAPIDetail(ctx, source, items[0].SourceID)
		if err != nil {
			t.Logf("   详情失败: %v", err)
			cancel()
			continue
		}
		t.Logf("   分集 %d 个，首集：%s %s", len(chapters), chapters[0].Title, truncate(chapters[0].VideoURL, 90))
		media, err := d.resolveDuanjuMedia(ctx, Task{DramaID: items[0].ID, Chapter: chapters[0], Index: 1})
		if err != nil {
			t.Logf("   取流失败: %v", err)
		} else {
			t.Logf("   取流: %s playlist=%d", truncate(media.URL, 90), len(media.Playlist))
		}
		cancel()
	}
}
