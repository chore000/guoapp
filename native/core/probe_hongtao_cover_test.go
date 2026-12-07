package core

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

// TestProbeHongtaoCover 排查红桃视频封面：打印取到的地址，并分别带/不带 Referer 探测可达性。
//
//	HG_PROBE_COVER=1 go test ./core/ -run TestProbeHongtaoCover -v
func TestProbeHongtaoCover(t *testing.T) {
	if os.Getenv("HG_PROBE_COVER") != "1" {
		t.Skip("set HG_PROBE_COVER=1 to probe hongtao covers")
	}
	downloader := &Downloader{cfg: Config{dataDir: t.TempDir(), Retries: 1, PageSize: 30},
		client: &http.Client{Timeout: 20 * time.Second}, limiter: newRequestLimiter(4, 0), providerHosts: map[string]string{}}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	items, _, err := downloader.fetchHongtaoCatalogPage(ctx, 1, "")
	if err != nil {
		t.Fatalf("目录失败: %v", err)
	}
	t.Logf("目录 %d 条", len(items))

	// 端到端走一遍 App 的封面管线（含 repair / 主机归一化 / 落盘）。
	engine, engineErr := newNativeEngine(t.TempDir())
	if engineErr == nil {
		defer engine.downloads.close()
		for index, item := range items {
			if index >= 3 {
				break
			}
			drama := nativeNormalize(item)
			started := time.Now()
			result, err := engine.prepareCover(ctx, drama)
			if err != nil {
				t.Logf("  prepareCover #%d 失败: %v", index, err)
				continue
			}
			payload, _ := result.(map[string]any)
			t.Logf("  prepareCover #%d OK path=%v size=%v (%s)", index,
				truncate(fmt.Sprintf("%v", payload["path"]), 60), payload["size"], time.Since(started).Round(10*time.Millisecond))
		}
	} else {
		t.Logf("引擎初始化失败: %v", engineErr)
	}

	client := &http.Client{Timeout: 15 * time.Second}
	for index, item := range items {
		if index >= 6 {
			break
		}
		normalized := nativeNormalize(item)
		cover := normalized.Cover
		scheme := "（空）"
		if strings.HasPrefix(cover, "https://") {
			scheme = "https"
		} else if strings.HasPrefix(cover, "http://") {
			scheme = "http"
		}
		t.Logf("#%d %-24s scheme=%-6s %s", index, truncate(normalized.Title, 24), scheme, truncate(cover, 120))
		if cover == "" {
			continue
		}
		for _, referer := range []string{"", hongguoBaseURL + "/"} {
			request, err := http.NewRequestWithContext(ctx, http.MethodGet, cover, nil)
			if err != nil {
				t.Logf("    referer=%-24q 构造失败: %v", referer, err)
				continue
			}
			if referer != "" {
				request.Header.Set("Referer", referer)
			}
			response, err := client.Do(request)
			if err != nil {
				t.Logf("    referer=%-24q 请求失败: %v", referer, err)
				continue
			}
			raw, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
			response.Body.Close()
			t.Logf("    referer=%-24q HTTP %d type=%-12s %dB", referer, response.StatusCode,
				response.Header.Get("Content-Type"), len(raw))
		}
	}
}
