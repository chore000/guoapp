package core

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

// TestProbeHongtaoCoverE2E 用真实失败封面的地址走完整 prepareCover 链路。
//
//	HG_PROBE_HTCOVERE2E=1 HG_PROBE_HTCOVERS=<url1>,<url2> go test ./core/ -run TestProbeHongtaoCoverE2E -v
func TestProbeHongtaoCoverE2E(t *testing.T) {
	if os.Getenv("HG_PROBE_HTCOVERE2E") != "1" {
		t.Skip("set HG_PROBE_HTCOVERE2E=1")
	}
	urls := strings.Split(os.Getenv("HG_PROBE_HTCOVERS"), ",")
	engine, err := newNativeEngine(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer engine.downloads.close()
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()

	for index, raw := range urls {
		cover := strings.TrimSpace(raw)
		if cover == "" {
			continue
		}
		drama := nativeDrama{
			ID:      providerDramaID(sourceHongtaoVideo, "e2e-"+string(rune('a'+index))),
			Source:  sourceHongtaoVideo,
			Title:   "e2e",
			Cover:   cover,
		}
		result, err := engine.prepareCover(ctx, drama)
		if err != nil {
			t.Logf("[%d] prepareCover 失败: %v", index, err)
			continue
		}
		payload, _ := result.(map[string]any)
		t.Logf("[%d] prepareCover OK path=%v size=%v", index, truncate(mapString(payload, "path"), 70), payload["size"])
	}
}
