package core

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 黄果 AI 应走站内搜索页 /search/video/<关键词>/，而不是在已加载目录中本地筛选。
func TestNativeCatalogHuangguoAISearchUsesSiteSearch(t *testing.T) {
	fixture, err := os.ReadFile(filepath.Join("testdata", "huangguoai_search.html"))
	if err != nil {
		t.Fatalf("读取样本失败: %v", err)
	}
	var requested string
	transport := sourceFixtureTransport(func(request *http.Request) (*http.Response, error) {
		if strings.Contains(request.URL.Path, "/search/video/") {
			requested = request.URL.String()
			return sourceFixtureResponse(request, 200, string(fixture)), nil
		}
		return sourceFixtureResponse(request, 404, "not found"), nil
	})
	engine := sourceFixtureEngine(t, transport)
	ctx := context.Background()

	result, err := engine.nativeCatalog(ctx, nativeInput{Source: sourceHuangguoAI, Query: "高三爱情故事", Page: 1})
	if err != nil {
		t.Fatalf("在线搜索失败: %v", err)
	}
	if !strings.Contains(requested, "/search/video/") {
		t.Fatalf("未请求站内搜索页，实际请求: %s", requested)
	}
	if result.LocalSearch {
		t.Fatal("应走站源在线搜索，实际回落到本地筛选")
	}
	if len(result.Items) == 0 {
		t.Fatal("未解析出搜索结果")
	}
	if got := result.Items[0].Title; got != "高三爱情故事" {
		t.Fatalf("首条命中错误: %q", got)
	}
	if result.Items[0].ID != providerDramaID(sourceHuangguoAI, "117") {
		t.Fatalf("首条 ID 错误: %q", result.Items[0].ID)
	}

	// 站点第 2 页起相关度明显下降，只返回首页结果
	second, err := engine.nativeCatalog(ctx, nativeInput{Source: sourceHuangguoAI, Query: "高三爱情故事", Page: 2})
	if err != nil {
		t.Fatalf("第二页请求失败: %v", err)
	}
	if len(second.Items) != 0 {
		t.Fatalf("第二页应直接返回空，实际 %d 条", len(second.Items))
	}
}
