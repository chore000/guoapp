package core

import (
	"context"
	"net/http"
	"os"
	"testing"
	"time"
)

// TestDuanjuTaoguoLiveCatalog 只在显式开启时联网，用于验证芒果内容接口的真实返回。
func TestDuanjuTaoguoLiveCatalog(t *testing.T) {
	if os.Getenv("TAOGUO_LIVE") != "1" {
		t.Skip("设置 TAOGUO_LIVE=1 才执行真实接口校验")
	}
	d := &Downloader{
		cfg:           Config{dataDir: t.TempDir(), Retries: 1, PageSize: 30, MaxPagesPerSort: 1},
		client:        &http.Client{Timeout: 20 * time.Second},
		limiter:       newRequestLimiter(3, 0),
		providerHosts: map[string]string{},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()

	items, more, err := d.fetchTaoguoCatalogPage(ctx, 1, "")
	if err != nil {
		t.Fatalf("桃果目录请求失败：%v", err)
	}
	if len(items) == 0 {
		t.Fatal("桃果目录没有返回任何剧集")
	}
	t.Logf("目录第 1 页：%d 部，还有下一页=%v，示例：%s（%s）", len(items), more, items[0].DisplayTitle(), items[0].SourceID)

	categories, err := d.fetchTaoguoCategories(ctx)
	if err != nil {
		t.Fatalf("桃果题材请求失败：%v", err)
	}
	t.Logf("题材分类：%d 个，示例：%v", len(categories), categories[:min(5, len(categories))])

	found, err := d.searchTaoguo(ctx, "都市")
	if err != nil {
		t.Fatalf("桃果搜索请求失败：%v", err)
	}
	if len(found) == 0 {
		t.Fatal("桃果搜索没有返回结果")
	}
	t.Logf("搜索「都市」：%d 部，示例：%s", len(found), found[0].DisplayTitle())

	filtered, _, err := d.fetchTaoguoCatalogPage(ctx, 1, "甜宠")
	if err != nil {
		t.Fatalf("桃果分类目录请求失败：%v", err)
	}
	t.Logf("分类「甜宠」：%d 部，示例：%s", len(filtered), filtered[0].DisplayTitle())
}
