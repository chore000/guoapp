package core

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strconv"
	"testing"
	"time"
)



func TestHongtaoKeyDerivation(t *testing.T) {
	key := hongtaoKey(1794326323093)
	if len(key) != 16 {
		t.Fatalf("unexpected key length: %d", len(key))
	}
	if string(key[6:]) != hongtaoKeySuffix {
		t.Fatalf("unexpected key suffix: %s", key[6:])
	}
	if string(key[:6]) != "323093" {
		t.Fatalf("unexpected key prefix: %s", key[:6])
	}
	if got := string(hongtaoKey(123)[:6]); got != "000123" {
		t.Fatalf("short timestamp was not padded: %s", got)
	}
}

func TestHongtaoEncryptDecryptRoundTrip(t *testing.T) {
	stamp := int64(1794326323093)
	payload := map[string]any{"osLanguage": "zh_CN", "contentId": "1674"}
	blob, err := hongtaoEncrypt(payload, stamp)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := hongtaoDecrypt(blob, stamp)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(plain), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["contentId"] != "1674" || decoded["osLanguage"] != "zh_CN" {
		t.Fatalf("round trip lost fields: %v", decoded)
	}
	// 时间戳不同则密钥不同，解出的明文必须是乱码而不是原文。
	other, err := hongtaoDecrypt(blob, stamp+1)
	if err == nil && other == plain {
		t.Fatal("decrypted with a different timestamp")
	}
}

func TestHongtaoUnpadRemovesZeroPadding(t *testing.T) {
	plain := []byte(`{"a":1}`)
	padded := append(append([]byte{}, plain...), bytes.Repeat([]byte{0}, 8)...)
	padded = append(padded, bytes.Repeat([]byte{16}, 16)...)
	if got := string(hongtaoUnpad(padded)); got != string(plain) {
		t.Fatalf("zero padding was not removed: %q", got)
	}
}

func hongtaoFixtureResponse(t *testing.T, request *http.Request, stamp int64, data map[string]any) *http.Response {
	t.Helper()
	blob, err := hongtaoEncrypt(data, stamp)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string]any{"code": 10000, "msg": "成功", "data": blob})
	if err != nil {
		t.Fatal(err)
	}
	return sourceFixtureResponse(request, http.StatusOK, string(body))
}

func TestHongtaoSourceUsesEncryptedEndpoints(t *testing.T) {
	var seen []string
	d := sourceFixtureDownloader(t, func(request *http.Request) (*http.Response, error) {
		seen = append(seen, request.URL.Path)
		if got := request.Header.Get("bundleId"); got != hongtaoBundleID {
			t.Errorf("bundleId header mismatch: %q", got)
		}
		stamp, err := strconv.ParseInt(request.Header.Get("t"), 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(request.Body)
		if err != nil {
			t.Fatal(err)
		}
		plain, err := hongtaoDecrypt(string(body), stamp)
		if err != nil {
			t.Fatal(err)
		}
		var payload map[string]any
		if err := json.Unmarshal([]byte(plain), &payload); err != nil {
			t.Fatal(err)
		}
		if payload["deviceId"] != hongtaoDeviceID {
			t.Errorf("deviceId payload mismatch: %v", payload["deviceId"])
		}
		switch request.URL.Path {
		case "/ht/users/appConfig":
			return hongtaoFixtureResponse(t, request, stamp, map[string]any{
				"appConfig": map[string]any{"videoTypeList": []any{
					map[string]any{"typeId": 1, "typeName": "国产"},
					map[string]any{"typeId": 5, "typeName": "动漫"},
				}},
			}), nil
		case "/ht/content/home":
			return hongtaoFixtureResponse(t, request, stamp, map[string]any{
				"contentClassifyList": []any{map[string]any{
					"classifyId": 4, "classifyName": "今日推荐",
					"contentList": []any{map[string]any{"contentId": 1674, "title": "首页样本"}},
				}},
			}), nil
		case "/ht/content/search":
			return hongtaoFixtureResponse(t, request, stamp, map[string]any{
				"totalPage": 3,
				"searchList": []any{map[string]any{
					"contentId": 1674, "title": "样本", "tags": "国产,无码",
					"buyPrice": 5.0, "unlockType": 3, "tryPlaySeconds": 30,
					"img": "https://cdn.example.test/cover.jpg",
				}},
			}), nil
		case "/ht/content/detail":
			return hongtaoFixtureResponse(t, request, stamp, map[string]any{
				"contentId": 1674, "title": "样本", "tags": "国产,无码",
				"playUrl": "https://cdn.example.test/index.m3u8",
				"unlockType": 3, "buyPrice": 5.0, "tryPlaySeconds": 30,
			}), nil
		}
		t.Fatalf("unexpected request path: %s", request.URL.Path)
		return nil, nil
	})

	categories, err := d.fetchHongtaoCategories(context.Background())
	if err != nil || len(categories) != 2 || categories[0].ID != "1" || categories[0].Name != "国产" {
		t.Fatalf("categories were not parsed: %+v %v", categories, err)
	}

	items, more, err := d.fetchHongtaoCatalogPage(context.Background(), 1, "1")
	if err != nil || len(items) != 1 || !more {
		t.Fatalf("catalog page was not parsed: %+v %v %v", items, more, err)
	}
	drama := items[0]
	if drama.ID != "hongtao-video:1674" || drama.Source != sourceHongtaoVideo || drama.SourceID != "1674" {
		t.Fatalf("unexpected drama identity: %+v", drama)
	}
	if drama.Title != "样本" || len(drama.Tags) != 2 || drama.Tags[0] != "国产" {
		t.Fatalf("unexpected drama metadata: %+v", drama)
	}
	if drama.BuyPrice != 5.0 || drama.UnlockType != 3 || drama.TryPlaySeconds != 30 {
		t.Fatalf("unlock metadata was lost: %+v", drama)
	}
	if drama.VIP == nil || !*drama.VIP {
		t.Fatalf("unlockable content was not marked as vip: %+v", drama)
	}

	detail, chapters, err := d.fetchHongtaoDetail(context.Background(), "1674")
	if err != nil || len(chapters) != 1 {
		t.Fatalf("detail was not parsed: %+v %v", detail, err)
	}
	if chapters[0].VideoURL != "https://cdn.example.test/index.m3u8" {
		t.Fatalf("unexpected play address: %+v", chapters[0])
	}
	if !chapters[0].VIP || chapters[0].BuyPrice != 5.0 || chapters[0].TryPlaySeconds != 30 {
		t.Fatalf("chapter unlock metadata was lost: %+v", chapters[0])
	}

	found := map[string]bool{}
	for _, path := range seen {
		found[path] = true
	}
	for _, path := range []string{"/ht/users/appConfig", "/ht/content/search", "/ht/content/detail"} {
		if !found[path] {
			t.Fatalf("endpoint %s was never called: %v", path, seen)
		}
	}
}

func TestHongtaoSourceIsRegistered(t *testing.T) {
	if !isDuanjuProviderSource(sourceHongtaoVideo) {
		t.Fatal("hongtao source is not registered")
	}
	if duanjuSourceName(sourceHongtaoVideo) != "红桃视频" {
		t.Fatalf("unexpected source name: %s", duanjuSourceName(sourceHongtaoVideo))
	}
	if canonicalProviderSource("红桃视频") != sourceHongtaoVideo {
		t.Fatal("hongtao alias was not canonicalized")
	}
	if canonicalProviderSource("红桃") != sourceTaoguo {
		t.Fatal("红桃短剧 alias must keep pointing at 桃果")
	}
	if !duanjuSupportsSearch(sourceHongtaoVideo) || !duanjuSupportsPaging(sourceHongtaoVideo) {
		t.Fatal("hongtao source must support search and paging")
	}
}

// TestProbeHongtaoVideoSource 红桃视频实网探针：分类、分类分页、搜索、详情与取流。
//
//	HG_PROBE_HONGTAO=1 go test -run TestProbeHongtaoVideoSource -v -timeout 600s
func TestProbeHongtaoVideoSource(t *testing.T) {
	if os.Getenv("HG_PROBE_HONGTAO") != "1" {
		t.Skip("set HG_PROBE_HONGTAO=1 to run the live hongtao probe")
	}
	engine, err := newNativeEngine(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer engine.downloads.close()
	engine.downloader.client = &http.Client{Timeout: 30 * time.Second}
	engine.downloader.limiter = newRequestLimiter(4, 0)
	d := engine.downloader

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	d.refreshHongtaoHosts(ctx)
	t.Logf("线路顺序: %v", d.hongtaoHostOrder())

	categories, err := d.fetchHongtaoCategories(ctx)
	if err != nil {
		t.Fatalf("分类读取失败: %v", err)
	}
	t.Logf("分类 %d 个", len(categories))
	for _, category := range categories {
		t.Logf("  分类 %s = %s", category.ID, category.Name)
	}

	items, more, err := d.fetchHongtaoCatalogPage(ctx, 1, "")
	if err != nil {
		t.Fatalf("首页目录失败: %v", err)
	}
	t.Logf("首页目录 %d 条, more=%t, 首条=%s", len(items), more, items[0].Title)

	if len(categories) > 0 {
		page1, more1, err := d.fetchHongtaoCatalogPage(ctx, 1, categories[0].ID)
		if err != nil {
			t.Fatalf("分类目录失败: %v", err)
		}
		page2, more2, err := d.fetchHongtaoCatalogPage(ctx, 2, categories[0].ID)
		if err != nil {
			t.Fatalf("分类翻页失败: %v", err)
		}
		t.Logf("分类 %s 首页 %d 条(more=%t) / 第二页 %d 条(more=%t)", categories[0].Name, len(page1), more1, len(page2), more2)
		if len(page1) > 0 && len(page2) > 0 && page1[0].SourceID == page2[0].SourceID {
			t.Log("警告：分类第二页与首页内容相同，翻页可能未生效")
		}
	}

	found, err := d.searchHongtao(ctx, "妈妈")
	if err != nil {
		t.Fatalf("搜索失败: %v", err)
	}
	t.Logf("搜索命中 %d 条, 首条=%s", len(found), found[0].Title)

	detail, chapters, err := d.fetchHongtaoDetail(ctx, found[0].SourceID)
	if err != nil {
		t.Fatalf("详情失败: %v", err)
	}
	t.Logf("详情: title=%s tags=%v unlockType=%d buyPrice=%.2f tryPlay=%d 分集=%d",
		detail.Title, detail.Tags, detail.UnlockType, detail.BuyPrice, detail.TryPlaySeconds, len(chapters))

	media, err := d.resolveHongtaoMedia(ctx, Task{
		DramaID:    providerDramaID(sourceHongtaoVideo, found[0].SourceID),
		DramaTitle: found[0].Title,
		Chapter:    chapters[0],
	})
	if err != nil {
		t.Fatalf("取流失败: %v", err)
	}
	t.Logf("取流 OK: %s 时长 %s 列表 %d 字节", media.URL, media.Duration, len(media.Playlist))

	guesses, err := d.hongtaoGuessList(ctx, found[0].SourceID)
	if err != nil {
		t.Fatalf("相关推荐失败: %v", err)
	}
	t.Logf("相关推荐 %d 条", len(guesses))

	ranks, err := d.hongtaoRankList(ctx, "")
	if err != nil {
		t.Fatalf("排行榜失败: %v", err)
	}
	t.Logf("排行榜 %d 条", len(ranks))
}
