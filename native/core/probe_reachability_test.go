package core

import (
	"context"
	"os"
	"testing"
	"time"
)

// 联网巡检探针：HG_PROBE_REACH=1 go test -run TestProbeSourceReachability -v
// 默认跳过，避免给常规测试引入网络依赖。
func TestProbeSourceReachability(t *testing.T) {
	if os.Getenv("HG_PROBE_REACH") == "" {
		t.Skip("设置 HG_PROBE_REACH=1 才会联网巡检")
	}
	previous := buildAllSources
	buildAllSources = "true"
	defer func() { buildAllSources = previous }()
	engine, err := newNativeEngine(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer engine.downloads.close()
	started := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	engine.sweepSourceReachability(ctx)
	t.Logf("一轮巡检耗时 %d ms", time.Since(started).Milliseconds())
	for _, item := range engine.sourceReachabilitySnapshot() {
		t.Logf("%-16s usable=%-5v state=%-8s failures=%d %s %dms %s",
			item.Source, item.Usable, item.State, item.Failures,
			item.Host, item.LatencyMS, item.Message)
	}
}
