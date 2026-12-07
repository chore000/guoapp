package core

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

// maccmsAPIFixture 构造一个假采集站：按 ac 参数返回不同 JSON。
func maccmsAPIFixture(t *testing.T, handler func(query map[string][]string) string) *Downloader {
	t.Helper()
	d := sourceFixtureDownloader(t, func(request *http.Request) (*http.Response, error) {
		query := request.URL.Query()
		body := handler(query)
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(body)),
			Request:    request,
		}, nil
	})
	d.providerHosts[sourceLiangzi] = "https://maccms.test"
	// 每个用例都从干净的分类缓存开始。
	maccmsAPITypeCache.Delete(sourceLiangzi)
	return d
}

func TestMaccmsAPIShortCategoriesPrefersExactAndSkipsBorderline(t *testing.T) {
	d := maccmsAPIFixture(t, func(query map[string][]string) string {
		return `{"code":1,"class":[
			{"type_id":53,"type_name":"擦边短剧"},
			{"type_id":12,"type_name":"动作片"},
			{"type_id":38,"type_name":"微短剧精选"},
			{"type_id":46,"type_name":"短剧"}
		]}`
	})
	items, err := d.fetchMaccmsAPICategories(context.Background(), sourceLiangzi)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("应只保留两个非擦边短剧分类，实际 %v", items)
	}
	if items[0].ID != "46" || items[0].Name != "短剧" {
		t.Fatalf("完全匹配的短剧分类应排第一，实际 %v", items)
	}
	if items[1].ID != "38" {
		t.Fatalf("次级匹配顺序异常: %v", items)
	}
}

func TestMaccmsAPICatalogUsesDiscoveredTypeAndPages(t *testing.T) {
	var seen []string
	d := maccmsAPIFixture(t, func(query map[string][]string) string {
		action := strings.Join(query["ac"], "")
		seen = append(seen, action+":"+strings.Join(query["t"], ""))
		if action == "list" {
			return `{"code":1,"class":[{"type_id":46,"type_name":"短剧"}]}`
		}
		return `{"code":1,"pagecount":9,"total":180,"list":[
			{"vod_id":101,"vod_name":"剧一","vod_remarks":"更新至第3集","vod_pic":"https://img/1.jpg",
			 "vod_play_from":"a$$$b","vod_play_url":"第01集$https://x/1.mp4$$$第01集$https://x/1.m3u8"},
			{"vod_id":102,"vod_name":"剧二","vod_remarks":"完结","vod_play_from":"b","vod_play_url":"全集$https://x/2.m3u8"},
			{"vod_id":"bad","vod_name":"坏数据"}
		]}`
	})
	items, hasMore, err := d.fetchMaccmsAPICatalogPage(context.Background(), sourceLiangzi, 3, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("无效条目应被丢弃，实际 %d 条", len(items))
	}
	if !hasMore {
		t.Fatal("pagecount=9 时第 3 页应还有更多")
	}
	if items[0].ID != "liangzi:101" || items[0].Title != "剧一" {
		t.Fatalf("剧集映射异常: %+v", items[0])
	}
	if items[0].ReleaseStatus != "" || items[1].ReleaseStatus != "finished" {
		t.Fatalf("完结状态识别异常: %q / %q", items[0].ReleaseStatus, items[1].ReleaseStatus)
	}
	if got := strings.Join(seen, ","); !strings.Contains(got, "detail:46") {
		t.Fatalf("应先用 class 里的 type_id 查目录，实际请求序列 %s", got)
	}
}

func TestMaccmsAPIDetailPicksM3U8Line(t *testing.T) {
	d := maccmsAPIFixture(t, func(map[string][]string) string {
		return `{"code":1,"list":[{
			"vod_id":205,"vod_name":"测试短剧","vod_remarks":"更新至第2集",
			"vod_play_from":"第一线$$$第二线",
			"vod_play_url":"第01集$https://x/1.mp4#第02集$https://x/2.mp4$$$第01集$https://y/1.m3u8#第02集$https://y/2.m3u8"
		}]}`
	})
	drama, chapters, err := d.fetchMaccmsAPIDetail(context.Background(), sourceLiangzi, "205")
	if err != nil {
		t.Fatal(err)
	}
	if drama.SourceID != "205" || drama.EpisodeCount != "2" {
		t.Fatalf("详情映射异常: %+v", drama)
	}
	if len(chapters) != 2 {
		t.Fatalf("应解析 2 集，实际 %d", len(chapters))
	}
	if !strings.Contains(chapters[0].VideoURL, "y/1.m3u8") {
		t.Fatalf("应优先选 m3u8 线路，实际 %s", chapters[0].VideoURL)
	}
	if chapters[1].Title != "第02集" || chapters[1].ID != chapters[0].ID[:strings.LastIndex(chapters[0].ID, ":")+1]+"2" {
		t.Fatalf("分集编号异常: %+v / %+v", chapters[0], chapters[1])
	}
}

func TestMaccmsAPIEpisodesHandlesPlainList(t *testing.T) {
	row := map[string]any{"vod_play_url": "https://a/1.m3u8#https://a/2.m3u8"}
	episodes := maccmsAPIEpisodes(row)
	if len(episodes) != 2 || episodes[0].URL != "https://a/1.m3u8" {
		t.Fatalf("无名称的裸地址列表解析异常: %+v", episodes)
	}
	if got := maccmsAPIPlayWeight("x$https://a/1.m3u8"); got != 3 {
		t.Fatalf("m3u8 权重应为 3，实际 %d", got)
	}
	if got := maccmsAPIPlayWeight("x$https://a/1.mp4"); got != 2 {
		t.Fatalf("mp4 权重应为 2，实际 %d", got)
	}
	if got := maccmsAPIPlayWeight("x$not-a-url"); got != 0 {
		t.Fatalf("非媒体地址权重应为 0，实际 %d", got)
	}
}

func TestMaccmsAPIRejectsErrorCode(t *testing.T) {
	d := maccmsAPIFixture(t, func(map[string][]string) string {
		return `{"code":0,"msg":"参数错误","list":[]}`
	})
	if _, _, err := d.fetchMaccmsAPICatalogPage(context.Background(), sourceLiangzi, 1, "46"); err == nil {
		t.Fatal("接口返回 code=0 时应报错")
	}
}

func TestMaccmsAPIDramaParsesTagsAndIntro(t *testing.T) {
	row := map[string]any{
		"vod_id":      json.Number("7"),
		"vod_name":    "带标签的剧",
		"vod_class":   "甜宠,重生",
		"vod_content": "<p>  一段简介&nbsp;文本 </p>",
		"vod_remarks": "已完结",
	}
	drama, ok := maccmsAPIDrama(row, sourceLiangzi)
	if !ok {
		t.Fatal("应为有效剧集")
	}
	if len(drama.Tags) != 2 || drama.Tags[0] != "甜宠" {
		t.Fatalf("标签解析异常: %v", drama.Tags)
	}
	if strings.Contains(drama.Intro, "<") || strings.Contains(drama.Intro, "&nbsp;") {
		t.Fatalf("简介应去掉 HTML: %q", drama.Intro)
	}
	if drama.ReleaseStatus != "finished" {
		t.Fatalf("完结状态识别异常: %q", drama.ReleaseStatus)
	}
}
