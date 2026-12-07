package core

import (
	"context"
	"net/http"
	"os"
	"testing"
	"time"
)

// TestProbeHongguoRanking 真实抓取红果榜单，验证互动数据与派生榜。
// 仅当 HG_PROBE_RANKING=1 时运行（联网）。
func TestProbeHongguoRanking(t *testing.T) {
	if os.Getenv("HG_PROBE_RANKING") != "1" {
		t.Skip("set HG_PROBE_RANKING=1 to run live probe")
	}
	d := &Downloader{cfg: Config{dataDir: t.TempDir(), Retries: 1, PageSize: 30},
		client: &http.Client{Timeout: 30 * time.Second}, limiter: newRequestLimiter(4, 0), providerHosts: map[string]string{}}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	board, _ := findRankingBoard("hongguo-hot")
	started := time.Now()
	page, err := d.fetchRankingPage(ctx, board, 1)
	if err != nil {
		t.Fatalf("基础榜抓取失败: %v", err)
	}
	t.Logf("总热播榜 %d 条，耗时 %s，更新文案 %q", len(page.Items), time.Since(started).Round(time.Millisecond), page.UpdatedText)
	for index, item := range page.Items {
		if index >= 5 {
			break
		}
		t.Logf("  #%d %s | 热度=%s 评分=%s 收藏=%s 点赞=%s 题材=%v",
			item.Rank, item.Drama.Title, item.Metric, item.Drama.Score, item.Collects, item.Likes, item.Drama.Tags)
	}

	derived, found := findRankingBoard("hongguo-collect")
	if !found {
		t.Fatal("收藏榜未注册")
	}
	started = time.Now()
	collected, err := d.fetchRankingPage(ctx, derived, 1)
	if err != nil {
		t.Fatalf("收藏榜失败: %v", err)
	}
	t.Logf("收藏榜 %d 条，耗时 %s", len(collected.Items), time.Since(started).Round(time.Millisecond))
	for index, item := range collected.Items {
		if index >= 5 {
			break
		}
		t.Logf("  #%d %s | %s 评分=%s", item.Rank, item.Drama.Title, item.Metric, item.Drama.Score)
	}

	scored, _ := findRankingBoard("hongguo-score")
	quality, err := d.fetchRankingPage(ctx, scored, 1)
	if err != nil {
		t.Fatalf("口碑榜失败: %v", err)
	}
	t.Logf("口碑榜 %d 条", len(quality.Items))
	for index, item := range quality.Items {
		if index >= 5 {
			break
		}
		t.Logf("  #%d %s | %s", item.Rank, item.Drama.Title, item.Metric)
	}

	for _, genre := range hongguoGenres {
		target, found := findRankingBoardByGenre(genre)
		if !found {
			t.Fatalf("%s 题材榜未注册", genre)
		}
		started = time.Now()
		topic, err := d.fetchRankingPage(ctx, target, 1)
		if err != nil {
			t.Logf("%s榜失败: %v", genre, err)
			continue
		}
		t.Logf("%s榜 %d 条 / 共 %d 页，耗时 %s", genre, len(topic.Items), topic.TotalPages, time.Since(started).Round(time.Millisecond))
		for index, item := range topic.Items {
			if index >= 3 {
				break
			}
			t.Logf("  #%d %s | %s 题材=%v", item.Rank, item.Drama.Title, item.Metric, item.Drama.Tags)
		}
	}

	if target, found := findRankingBoardByGenre("都市"); found {
		secondStart := time.Now()
		second, err := d.fetchRankingPage(ctx, target, 2)
		if err != nil {
			t.Fatalf("都市榜第二页失败: %v", err)
		}
		t.Logf("都市榜第 2 页 %d 条，耗时 %s，首条 #%d %s", len(second.Items), time.Since(secondStart).Round(time.Millisecond), second.Items[0].Rank, second.Items[0].Drama.Title)
	}
}

// findRankingBoardByGenre 按题材找榜单，方便探针遍历。
func findRankingBoardByGenre(genre string) (rankingBoard, bool) {
	for _, board := range rankingBoards {
		if board.deriveGenre == genre {
			return board, true
		}
	}
	return rankingBoard{}, false
}
