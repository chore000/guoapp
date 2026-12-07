package core

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

// TestProbeHongtaoGetDownURLParams 枚举 /ht/content/getDownUrl 的必填参数名。
// contentId 单独调用返回「参数错误」，说明还缺一个必填项，这里按常见命名成对试探。
//
//	HG_PROBE_HTDOWNPARAMS=1 go test ./core/ -run TestProbeHongtaoGetDownURLParams -v
func TestProbeHongtaoGetDownURLParams(t *testing.T) {
	if os.Getenv("HG_PROBE_HTDOWNPARAMS") != "1" {
		t.Skip("set HG_PROBE_HTDOWNPARAMS=1")
	}
	downloader := &Downloader{cfg: Config{dataDir: t.TempDir(), Retries: 1, PageSize: 30},
		client: &http.Client{Timeout: 25 * time.Second}, limiter: newRequestLimiter(4, 0), providerHosts: map[string]string{}}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Second)
	defer cancel()

	found, err := downloader.searchHongtao(ctx, "妈妈")
	if err != nil || len(found) == 0 {
		t.Fatalf("搜索失败: %v", err)
	}
	contentID := found[0].SourceID
	t.Logf("样本 contentId=%s", contentID)

	candidates := []string{
		"videoId", "vid", "id", "ids", "contentIds", "seriesId", "episodeId",
		"downType", "type", "resolution", "definition", "quality", "clarity",
		"hd", "downId", "url", "cid", "contentIdx", "isDown", "downSource",
		"line", "rate", "pixel", "size", "name", "fileName", "videoUrl",
	}
	hits := 0
	for _, name := range candidates {
		payload := map[string]any{"contentId": contentID, name: 1}
		data, err := downloader.hongtaoCall(ctx, "/ht/content/getDownUrl", payload)
		message := ""
		if err != nil {
			message = err.Error()
		}
		if err == nil {
			encoded, _ := json.Marshal(data)
			text := string(encoded)
			kind := "成功"
			if strings.Contains(text, "m3u8") {
				kind = "成功[含m3u8]"
			} else if strings.Contains(text, "mp4") {
				kind = "成功[含mp4]"
			}
			t.Logf("%-14s %s %s", name, kind, truncate(text, 200))
			hits++
		} else if !strings.Contains(message, "参数错误") {
			t.Logf("%-14s 其他错误: %s", name, truncate(message, 80))
			hits++
		}
		time.Sleep(220 * time.Millisecond)
	}
	if hits == 0 {
		t.Log("全部候选仍是「参数错误」")
	}

	// 再试需要"先兑换/购买"的可能：直接看错误码细分
	for _, payload := range []map[string]any{
		{"contentId": contentID, "downType": "mp4"},
		{"contentId": contentID, "downType": 2},
		{"contentId": contentID, "type": "2"},
		{"contentId": contentID, "quality": "1080"},
	} {
		data, err := downloader.hongtaoCall(ctx, "/ht/content/getDownUrl", payload)
		if err != nil {
			t.Logf("组合 %-34s %s", keysOf(payload), truncate(err.Error(), 60))
		} else {
			encoded, _ := json.Marshal(data)
			t.Logf("组合 %-34s 成功 %s", keysOf(payload), truncate(string(encoded), 200))
		}
		time.Sleep(220 * time.Millisecond)
	}
}
