package core

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"testing"
	"time"
)

// TestProbeHongguoWebFallback 检查网页播放页匹配率与 360p 直链可用率，
// 判断「网页不匹配就提前返回」是否导致部分剧集无法播放。
func TestProbeHongguoWebFallback(t *testing.T) {
	if os.Getenv("HG_PROBE_HGWEB") != "1" {
		t.Skip("set HG_PROBE_HGWEB=1")
	}
	engine, err := newNativeEngine(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer engine.downloads.close()
	engine.downloader.client = &http.Client{Timeout: 25 * time.Second}
	ctx, cancel := context.WithTimeout(context.Background(), 240*time.Second)
	defer cancel()

	page, err := engine.nativeCatalog(ctx, nativeInput{Source: sourceHongguo, Page: 1, Force: true})
	if err != nil {
		t.Fatal(err)
	}
	matched, mismatched, publicOK, publicBad := 0, 0, 0, 0
	for index, item := range page.Items {
		if index >= 4 {
			break
		}
		raw, err := engine.nativeDetail(ctx, item)
		if err != nil {
			continue
		}
		payload, _ := raw.(map[string]any)
		chapters, _ := payload["chapters"].([]Chapter)
		seriesID := item.SourceID
		for position := 0; position < 4 && position < len(chapters); position++ {
			videoID := trimCencPrefix(chapters[position].VideoURL)
			if videoID == "" {
				continue
			}
			pageURL := hongguoBaseURL + "/player/" + seriesID + "/" + videoID
			body, fetchErr := engine.downloader.fetchProviderText(ctx, pageURL, hongguoBaseURL+"/")
			ok := false
			if fetchErr == nil {
				loaded := routerLoaderMap(parseRouterData(body), "player_", "player_page")
				ok = mapString(loaded, "vid") == videoID && mapString(loaded, "series_id") == seriesID
			}
			if ok {
				matched++
			} else {
				mismatched++
			}
			_, publicErr := engine.downloader.hongguoPublicMedia(ctx, videoID)
			if publicErr == nil {
				publicOK++
			} else {
				publicBad++
			}
			if !ok {
				t.Logf("网页不匹配: 剧=%-14s 第%d集 vid=%s fetchErr=%v", truncate(item.Title, 14), position+1, videoID, fetchErr)
			}
		}
	}
	t.Logf("网页匹配 %d / 不匹配 %d ; 360p可用 %d / 不可用 %d", matched, mismatched, publicOK, publicBad)
}

// TestProbeHongguoWebMismatchFallback 用不存在的 seriesID 强制播放页不匹配，
// 验证仍会回落到 SEO 静态直链（此前会直接报"未返回所请求的剧集"）。
func TestProbeHongguoWebMismatchFallback(t *testing.T) {
	if os.Getenv("HG_PROBE_HGWEB") != "1" {
		t.Skip("set HG_PROBE_HGWEB=1")
	}
	engine, err := newNativeEngine(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer engine.downloads.close()
	engine.downloader.client = &http.Client{Timeout: 25 * time.Second}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	videoID := os.Getenv("HG_PROBE_VID")
	if videoID == "" {
		videoID = "7701336636495252504"
	}
	media, err := engine.downloader.resolveHongguoWebMedia(ctx, "999999999999999999", videoID)
	if err != nil {
		t.Fatalf("页面不匹配时应回落到直链，实际报错: %v", err)
	}
	t.Logf("页面不匹配 -> 回落成功 q=%d %s", media.Quality, truncate(media.URL, 90))
}

func trimCencPrefix(value string) string {
	const prefix = "hongguo-cenc://"
	if len(value) > len(prefix) && value[:len(prefix)] == prefix {
		return value[len(prefix):]
	}
	return ""
}

var _ = fmt.Sprintf
