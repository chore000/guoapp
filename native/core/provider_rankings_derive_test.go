package core

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/html"
)

func TestHongguoCountValue(t *testing.T) {
	for _, test := range []struct {
		text string
		want float64
	}{
		{"66.7万收藏", 667000},
		{"187.3万点赞", 1873000},
		{"5840万热度", 58400000},
		{"1.2亿热度", 120000000},
		{"999", 999},
		{"5.8", 5.8},
		{"", 0},
		{"热度", 0},
	} {
		if got := hongguoCountValue(test.text); got != test.want {
			t.Fatalf("%q => %v, 期望 %v", test.text, got, test.want)
		}
	}
}

const hongguoRankingArticleFixture = `<article aria-labelledby="rank-title-7699404840157334552">
<a href="/detail?series_id=7699404840157334552"><h2 id="rank-title-7699404840157334552">修仙归来，我的未婚妻藏不住了</h2></a>
<a href="/detail?series_id=7699404840157334552" aria-label="查看修仙归来，我的未婚妻藏不住了全部剧集">1</a>
<img src="https://p3-novel.byteimg.com/cover.jpeg" alt="">
<p class="metrics"><span>5840万热度</span></p>
<ul aria-label="作品互动数据"><li>评分5.8</li><li>66.7万收藏</li><li>187.3万点赞</li></ul>
<p class="categories"><span>玄幻</span><span>都市</span></p>
<p class="desc">昆仑苦修十九年的庞天冲，奉师命下山红尘练心。</p>
</article>`

func TestHongguoRankingArticleParsesEngagement(t *testing.T) {
	document, err := html.Parse(strings.NewReader(hongguoRankingArticleFixture))
	if err != nil {
		t.Fatal(err)
	}
	articles := providerHTMLNodes(document, func(node *html.Node) bool {
		return node.Data == "article"
	})
	if len(articles) != 1 {
		t.Fatalf("fixture 应只有一个 article，实际 %d", len(articles))
	}
	item, valid := parseHongguoRankingArticle(articles[0])
	if !valid {
		t.Fatal("卡片解析失败")
	}
	if item.Collects != "66.7万收藏" {
		t.Fatalf("收藏数未解析: %q", item.Collects)
	}
	if item.Likes != "187.3万点赞" {
		t.Fatalf("点赞数未解析: %q", item.Likes)
	}
	if item.Drama.Score != "5.8" || item.Drama.Heat != "5840万热度" {
		t.Fatalf("评分或热度解析异常: score=%q heat=%q", item.Drama.Score, item.Drama.Heat)
	}
	if len(item.Drama.Tags) != 2 || item.Drama.Tags[0] != "玄幻" {
		t.Fatalf("题材解析异常: %v", item.Drama.Tags)
	}
}

// seedHongguoBaseRankings 往榜单缓存里预填四个基础榜的首页，避免测试联网。
func seedHongguoBaseRankings(d *Downloader, items []rankingItem) {
	d.rankings.pages = map[string]rankingPage{}
	d.rankings.pending = map[string]*rankingCall{}
	for _, boardID := range hongguoPopularBoards {
		for page := 1; page <= hongguoDerivedSourcePages; page++ {
			slice := []rankingItem{}
			if page == 1 {
				slice = append(slice, items...)
			}
			d.rankings.pages[boardID+":"+fmt.Sprint(page)] = rankingPage{
				BoardID: boardID, Page: page, Items: slice, FetchedAt: time.Now(),
			}
		}
	}
}

func derivedRankingItem(id, score, collects, heat string, tags ...string) rankingItem {
	return rankingItem{
		Drama:    Drama{ID: providerDramaID(sourceHongguo, id), Source: sourceHongguo, SourceID: id, Title: "剧" + id, Score: score, Heat: heat, Tags: tags},
		Collects: collects,
		Metric:   heat,
	}
}

func TestHongguoDerivedRankingSortsByScore(t *testing.T) {
	items := []rankingItem{
		derivedRankingItem("7700000000000010001", "5.8", "66.7万收藏", "5840万热度"),
		derivedRankingItem("7700000000000010002", "9.1", "10万收藏", "1200万热度"),
		derivedRankingItem("7700000000000010003", "7.4", "88万收藏", "300万热度"),
		derivedRankingItem("7700000000000010004", "", "5万收藏", "100万热度"),
	}
	d := &Downloader{cfg: Config{dataDir: ""}, client: &http.Client{}, limiter: newRequestLimiter(4, 0), providerHosts: map[string]string{}}
	seedHongguoBaseRankings(d, items)

	board, found := findRankingBoard("hongguo-score")
	if !found {
		t.Fatal("口碑榜未注册")
	}
	page, err := d.fetchRankingPage(context.Background(), board, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 3 {
		t.Fatalf("无评分的剧应被剔除，实际 %d 条", len(page.Items))
	}
	if page.Items[0].Drama.SourceID != "7700000000000010002" || page.Items[1].Drama.SourceID != "7700000000000010003" {
		t.Fatalf("评分排序错误: %s, %s", page.Items[0].Drama.SourceID, page.Items[1].Drama.SourceID)
	}
	if page.Items[0].Rank != 1 || page.Items[2].Rank != 3 {
		t.Fatalf("排名应重编号: %d..%d", page.Items[0].Rank, page.Items[2].Rank)
	}
	if page.Items[0].Metric != "评分9.1" {
		t.Fatalf("口碑榜指标应展示评分，实际 %q", page.Items[0].Metric)
	}
}

func TestHongguoDerivedRankingSortsByCollects(t *testing.T) {
	items := []rankingItem{
		derivedRankingItem("7700000000000020001", "5.8", "66.7万收藏", "5840万热度"),
		derivedRankingItem("7700000000000020002", "9.1", "10万收藏", "1200万热度"),
		derivedRankingItem("7700000000000020003", "7.4", "120万收藏", "300万热度"),
	}
	d := &Downloader{cfg: Config{dataDir: ""}, client: &http.Client{}, limiter: newRequestLimiter(4, 0), providerHosts: map[string]string{}}
	seedHongguoBaseRankings(d, items)

	board, _ := findRankingBoard("hongguo-collect")
	page, err := d.fetchRankingPage(context.Background(), board, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 3 || page.Items[0].Drama.SourceID != "7700000000000020003" {
		t.Fatalf("收藏排序错误: %+v", page.Items)
	}
	if page.Items[0].Metric != "120万收藏" {
		t.Fatalf("收藏榜指标应展示收藏数，实际 %q", page.Items[0].Metric)
	}
	second, err := d.fetchRankingPage(context.Background(), board, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(second.Items) != 0 || second.TotalPages != 1 {
		t.Fatalf("超出范围的页应返回空列表，实际 %d 条 / 共 %d 页", len(second.Items), second.TotalPages)
	}
}

func TestRankingBoardsIntegrity(t *testing.T) {
	seen := map[string]bool{}
	for _, board := range rankingBoards {
		if board.ID == "" || board.Name == "" {
			t.Fatalf("榜单缺少 ID 或名称: %+v", board)
		}
		if seen[board.ID] {
			t.Fatalf("榜单 ID 重复: %s", board.ID)
		}
		seen[board.ID] = true
	}
	for _, board := range rankingBoards {
		if len(board.deriveFrom) == 0 {
			continue
		}
		if board.deriveGenre != "" {
			known := false
			for _, genre := range hongguoGenres {
				if genre == board.deriveGenre {
					known = true
					break
				}
			}
			if !known {
				t.Fatalf("%s 引用了未登记的题材 %q", board.ID, board.deriveGenre)
			}
			if board.deriveField != "" {
				t.Fatalf("%s 不能同时按题材和指标排序", board.ID)
			}
		} else if board.deriveField != "score" && board.deriveField != "collects" {
			t.Fatalf("%s 的派生字段无效: %q", board.ID, board.deriveField)
		}
		for _, sourceID := range board.deriveFrom {
			source, found := findRankingBoard(sourceID)
			if !found {
				t.Fatalf("%s 引用了不存在的来源榜 %s", board.ID, sourceID)
			}
			if len(source.deriveFrom) > 0 {
				t.Fatalf("%s 不能引用另一个派生榜 %s", board.ID, sourceID)
			}
			if source.Source != board.Source {
				t.Fatalf("%s 与来源榜 %s 的站源不一致", board.ID, sourceID)
			}
		}
	}
	hongguo := 0
	for _, board := range rankingBoards {
		if board.Source == sourceHongguo {
			hongguo++
		}
	}
	if hongguo < len(hongguoGenres)+6 {
		t.Fatalf("红果榜单应至少 %d 个，实际 %d 个", len(hongguoGenres)+6, hongguo)
	}
}

func TestHongguoCanonicalGenre(t *testing.T) {
	for _, test := range []struct {
		tag  string
		want string
	}{
		{"都市", "都市"},
		{"都市爱情", "都市"},
		{" 恋爱 ", "爱情"},
		{"逆袭翻身", "逆袭"},
		{"修真", "玄幻"},
		{"系统", "脑洞"},
		{"205", ""},
		{"", ""},
		{"这是一个特别长的标签不该当题材用", ""},
	} {
		if got := hongguoCanonicalGenre(test.tag); got != test.want {
			t.Fatalf("%q => %q，期望 %q", test.tag, got, test.want)
		}
	}
}

func TestHongguoDerivedGenreRankingFiltersByTag(t *testing.T) {
	items := []rankingItem{
		derivedRankingItem("7700000000000030001", "8.0", "10万收藏", "500万热度", "都市", "爱情"),
		derivedRankingItem("7700000000000030002", "7.0", "20万收藏", "900万热度", "都市爱情", "甜宠"),
		derivedRankingItem("7700000000000030003", "7.5", "30万收藏", "200万热度", "穿越"),
		derivedRankingItem("7700000000000030004", "6.0", "40万收藏", "100万热度", "205"),
	}
	d := &Downloader{cfg: Config{dataDir: ""}, client: &http.Client{}, limiter: newRequestLimiter(4, 0), providerHosts: map[string]string{}}
	seedHongguoBaseRankings(d, items)

	board, found := findRankingBoard("hongguo-urban")
	if !found {
		t.Fatal("都市榜未注册")
	}
	page, err := d.fetchRankingPage(context.Background(), board, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 2 {
		t.Fatalf("都市榜应只保留 2 部剧，实际 %d 条: %+v", len(page.Items), page.Items)
	}
	if page.Items[0].Drama.SourceID != "7700000000000030002" {
		t.Fatalf("题材榜应按热度排序，首位实际 %s", page.Items[0].Drama.SourceID)
	}
	if page.Items[0].Metric != "900万热度" {
		t.Fatalf("题材榜指标应展示热度，实际 %q", page.Items[0].Metric)
	}
	if page.Items[1].Rank != 2 {
		t.Fatalf("排名应重编号，实际 %d", page.Items[1].Rank)
	}
}

func TestHongguoDerivedGenreRankingPaginates(t *testing.T) {
	items := make([]rankingItem, 0, 45)
	for index := 0; index < 45; index++ {
		heat := fmt.Sprintf("%d万热度", 45-index)
		items = append(items, derivedRankingItem(fmt.Sprintf("77000000000000%05d", index), "8.0", "10万收藏", heat, "穿越"))
	}
	d := &Downloader{cfg: Config{dataDir: ""}, client: &http.Client{}, limiter: newRequestLimiter(4, 0), providerHosts: map[string]string{}}
	seedHongguoBaseRankings(d, items)

	board, _ := findRankingBoard("hongguo-cross")
	first, err := d.fetchRankingPage(context.Background(), board, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Items) != hongguoDerivedBoardSize || first.TotalPages != 3 || first.HasMore != true {
		t.Fatalf("首页应满页并提示还有更多: %d 条 / %d 页 / hasMore=%v", len(first.Items), first.TotalPages, first.HasMore)
	}
	last, err := d.fetchRankingPage(context.Background(), board, 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(last.Items) != 5 || last.HasMore {
		t.Fatalf("末页应为 5 条且不再有更多: %d 条 / hasMore=%v", len(last.Items), last.HasMore)
	}
	if last.Items[0].Rank != 2*hongguoDerivedBoardSize+1 {
		t.Fatalf("末页排名应接着编号，实际 %d", last.Items[0].Rank)
	}
}
