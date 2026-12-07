package core

import (
	"context"
	"os"
	"strconv"
	"testing"
	"time"
)

// TestProbeLocalDanmaku 联网验证：已下载的分集走本地播放时也能取到弹幕。
// 使用真实应用数据目录（含下载记录），仅当 HG_LOCAL_DM=1 时运行。
func TestProbeLocalDanmaku(t *testing.T) {
	if os.Getenv("HG_LOCAL_DM") != "1" {
		t.Skip("set HG_LOCAL_DM=1 to run local danmaku probe")
	}
	drama := os.Getenv("HG_LOCAL_DRAMA")
	if drama == "" {
		drama = "hongguo:7696063519455726617"
	}
	index := 9
	if raw := os.Getenv("HG_LOCAL_INDEX"); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			index = parsed
		}
	}
	directory := os.Getenv("HG_APP_DIR")
	if directory == "" {
		directory = `C:\Users\chore\AppData\Roaming\真果鉴\真果鉴`
	}
	engine, err := newNativeEngine(directory)
	if err != nil {
		t.Fatalf("引擎初始化失败: %v", err)
	}
	defer engine.downloads.close()

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	plan, err := engine.nativeResolve(ctx, nativeInput{Drama: nativeDrama{ID: drama}, Index: index, Action: "prepare"})
	if err != nil {
		t.Fatalf("解析播放失败: %v", err)
	}
	t.Logf("播放计划：本地=%v 集号=%s 会话=%s 质量=%dp", plan.Local, plan.DanmakuID, truncate(plan.Session, 8), plan.Quality)
	if !plan.Local {
		t.Fatalf("该集应命中本地文件，实际走了在线线路")
	}
	if plan.Session == "" || plan.DanmakuID == "" {
		t.Fatal("本地播放未下发弹幕会话")
	}

	page, err := engine.nativeDanmaku(ctx, nativeInput{PlaybackSession: plan.Session, StartMS: 0, DurationMS: 30000})
	if err != nil {
		t.Fatalf("弹幕拉取失败: %v", err)
	}
	t.Logf("弹幕：本段 %d 条，累计 %d 条，下一段起点 %dms", len(page.Items), page.Total, page.NextMS)
	for position, item := range page.Items {
		if position >= 5 {
			break
		}
		t.Logf("  %.1fs %s", float64(item.TimeMS)/1000, truncate(item.Text, 30))
	}
	if len(page.Items) == 0 {
		t.Log("该时间段没有弹幕（可能本集较冷门）")
	}
}
