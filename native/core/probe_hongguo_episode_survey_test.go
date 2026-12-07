package core

import (
	"context"
	"os"
	"testing"
	"time"
)

// TestProbeHongguoEpisodeSurvey 逐集检查红果的公开线路可用性：
// 播放页是否匹配、loaderData 是否带明文地址、SEO 直链是否 404。
//
//	HG_PROBE_HGSURVEY=1 go test ./core/ -run TestProbeHongguoEpisodeSurvey -v
func TestProbeHongguoEpisodeSurvey(t *testing.T) {
	if os.Getenv("HG_PROBE_HGSURVEY") != "1" {
		t.Skip("set HG_PROBE_HGSURVEY=1")
	}
	engine, err := newNativeEngine(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer engine.downloads.close()
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Second)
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
	t.Logf("剧《%s》共 %d 集", item.Title, len(chapters))

	matched, publicOK, publicBad := 0, 0, 0
	limit := 12
	if len(chapters) < limit {
		limit = len(chapters)
	}
	for index := 0; index < limit; index++ {
		videoID := trimCencPrefix(chapters[index].VideoURL)
		if videoID == "" {
			t.Logf("  第%d集 无 cenc 地址: %s", index+1, truncate(chapters[index].VideoURL, 60))
			continue
		}
		_, mediaErr := engine.downloader.resolveHongguoMedia(ctx, Task{
			DramaID: item.ID, DramaTitle: item.Title, Chapter: chapters[index], Index: index, Total: len(chapters),
		})
		pageURL := hongguoBaseURL + "/player/" + item.SourceID + "/" + videoID
		body, fetchErr := engine.downloader.fetchProviderText(ctx, pageURL, hongguoBaseURL+"/")
		isMatched := false
		addressCount := 0
		if fetchErr == nil {
			loaded := routerLoaderMap(parseRouterData(body), "player_", "player_page")
			isMatched = mapString(loaded, "vid") == videoID && mapString(loaded, "series_id") == item.SourceID
			info, _ := loaded["video_player_info"].(map[string]any)
			addressCount = len(hongguoMediaAddresses(info))
		}
		_, pubErr := engine.downloader.hongguoPublicMedia(ctx, videoID)
		if isMatched {
			matched++
		}
		if pubErr == nil {
			publicOK++
		} else {
			publicBad++
		}
		verdict := "可取流"
		if mediaErr != nil {
			verdict = "失败: " + truncate(mediaErr.Error(), 46)
		}
		t.Logf("  第%-2d集 vid=%-20s 页面匹配=%-5v 明文地址=%d 公开直链=%-5v → %s",
			index+1, videoID, isMatched, addressCount, pubErr == nil, verdict)
		time.Sleep(400 * time.Millisecond)
	}
	t.Logf("汇总: 页面匹配 %d/%d, 公开直链可用 %d, 不可用 %d", matched, limit, publicOK, publicBad)
}
