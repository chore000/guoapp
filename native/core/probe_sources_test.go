package core

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// 非红果站源的稳定性探针。
// 只读探测，不写业务数据；仅在 HG_PROBE_SOURCES=1 时联网运行。
//
//	HG_PROBE_SOURCES=1 HG_PROBE_ROUNDS=2 go test -run TestProbeSourceHealth -v -timeout 900s
func TestProbeSourceHealth(t *testing.T) {
	if os.Getenv("HG_PROBE_SOURCES") != "1" {
		t.Skip("set HG_PROBE_SOURCES=1 to run live source probe")
	}
	rounds := 2
	if raw := os.Getenv("HG_PROBE_ROUNDS"); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			rounds = parsed
		}
	}
	engine, err := newNativeEngine(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer engine.downloads.close()
	engine.downloader.client = &http.Client{Timeout: 30 * time.Second}
	engine.downloader.limiter = newRequestLimiter(4, 0)
	engine.downloader.cfg.Retries = 1

	sources := []string{
		sourceHuangdou,
		sourceHuangguoAI,
		sourceHuangju,
		sourceYeguo,
		sourceDSD,
		sourceSorani,
		sourceGuipian,
		sourceHanxiaoquan,
	}
	for _, spec := range duanjuProviderCatalog {
		sources = append(sources, spec.ID)
	}
	if only := os.Getenv("HG_PROBE_ONLY"); only != "" {
		sources = strings.Split(only, ",")
	}

	for _, source := range sources {
		// 允许临时指定备用域名，用来验证迁移后的站点是否还能用。
		if host := os.Getenv("HG_PROBE_HOST_" + strings.ToUpper(source)); host != "" {
			engine.downloader.providerHosts[source] = host
		}
		catalogOK, catalogTotal, catalogErr := 0, 0, ""
		var item nativeDrama
		var catalogCost time.Duration
		for round := 0; round < rounds; round++ {
			ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			started := time.Now()
			result, err := engine.nativeCatalog(ctx, nativeInput{Source: source, Page: 1, Force: true})
			cost := time.Since(started)
			cancel()
			if err != nil || len(result.Items) == 0 {
				if err == nil {
					err = fmt.Errorf("返回 0 条")
				}
				if catalogErr == "" {
					catalogErr = err.Error()
				}
				continue
			}
			catalogOK++
			catalogTotal += len(result.Items)
			catalogCost += cost
			if item.ID == "" {
				item = result.Items[0]
			}
		}
		if catalogOK == 0 {
			t.Logf("%-14s 目录 0/%d  失败: %s", source, rounds, catalogErr)
			continue
		}
		average := catalogCost / time.Duration(catalogOK)

		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		detailStart := time.Now()
		raw, detailErr := engine.nativeDetail(ctx, item)
		detailCost := time.Since(detailStart)
		cancel()
		if detailErr != nil {
			t.Logf("%-14s 目录 %d/%d 均 %d 条 %s | 详情失败: %v", source, catalogOK, rounds, catalogTotal/catalogOK, average.Round(time.Millisecond), detailErr)
			continue
		}
		payload, _ := raw.(map[string]any)
		chapters, _ := payload["chapters"].([]Chapter)
		if len(chapters) == 0 {
			t.Logf("%-14s 目录 %d/%d 均 %d 条 %s | 详情无分集", source, catalogOK, rounds, catalogTotal/catalogOK, average.Round(time.Millisecond))
			continue
		}

		mediaStart := time.Now()
		ctx, cancel = context.WithTimeout(context.Background(), 60*time.Second)
		media, mediaErr := engine.downloader.resolveProviderMedia(ctx, Task{
			DramaID:    item.ID,
			DramaTitle: item.Title,
			Chapter:    chapters[0],
			Index:      0,
			Total:      len(chapters),
		})
		mediaCost := time.Since(mediaStart)
		cancel()
		if mediaErr != nil {
			t.Logf("%-14s 目录 %d/%d 均 %d 条 %s | 详情 %d 集 %s | 取流失败: %v",
				source, catalogOK, rounds, catalogTotal/catalogOK, average.Round(time.Millisecond),
				len(chapters), detailCost.Round(time.Millisecond), mediaErr)
			continue
		}
		kind := "直链"
		switch {
		case media.Playlist != "":
			kind = "m3u8"
		case len(media.CENCKey) > 0:
			kind = "CENC"
		case len(media.Variants) > 0:
			kind = "多档"
		}
		t.Logf("%-14s 目录 %d/%d 均 %d 条 %s | 详情 %d 集 %s | 取流 OK(%s, q=%d) %s | %s",
			source, catalogOK, rounds, catalogTotal/catalogOK, average.Round(time.Millisecond),
			len(chapters), detailCost.Round(time.Millisecond), kind, media.Quality,
			mediaCost.Round(time.Millisecond), truncate(media.URL, 60))
	}
}
