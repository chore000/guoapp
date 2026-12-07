package core

import (
	"testing"
)

// TestLocalPlaybackDanmaku 验证本地文件播放也会登记弹幕会话：
// 下载记录里的分集标识要能反查成剧号+视频号，并写进播放会话供弹幕接口使用。
func TestLocalPlaybackDanmaku(t *testing.T) {
	const series = "7696063519455726617"
	const video = "7696063519455726999"
	const drama = "hongguo:" + series
	const index = 3

	engine := &nativeEngine{
		playbacks: map[string]nativePlaybackChoice{},
		downloads: &nativeDownloads{jobs: map[string]*nativeDownloadRecord{}},
	}
	engine.downloads.jobs[nativeDownloadID(drama, index)] = &nativeDownloadRecord{
		nativeDownloadJob: nativeDownloadJob{
			Chapter: Chapter{Source: sourceHongguo, VideoURL: "hongguo-cenc://" + video},
			Index:   index,
			State:   "completed",
		},
		File: "media.mp4",
	}

	plan := engine.attachLocalDanmaku(nativePlan{Local: true, URL: "D:/tmp/media.mp4"}, drama, index)
	if plan.Session == "" {
		t.Fatal("本地播放应登记弹幕会话")
	}
	if plan.DanmakuID != video {
		t.Fatalf("弹幕集号应为 %s，实际 %s", video, plan.DanmakuID)
	}
	choice, exists := engine.playbacks[plan.Session]
	if !exists {
		t.Fatal("播放会话未登记")
	}
	if choice.danmakuSeries != series || choice.danmakuVideo != video {
		t.Fatalf("会话弹幕标识错误: %s / %s", choice.danmakuSeries, choice.danmakuVideo)
	}

	// 没有下载记录时不应伪造会话。
	missing := engine.attachLocalDanmaku(nativePlan{Local: true}, drama, index+1)
	if missing.Session != "" || missing.DanmakuID != "" {
		t.Fatal("缺少分集标识时不应登记会话")
	}

	// 非红果来源不参与弹幕。
	other := engine.attachLocalDanmaku(nativePlan{Local: true}, "huangguo:123", 1)
	if other.Session != "" {
		t.Fatal("非红果来源不应登记弹幕会话")
	}
}
