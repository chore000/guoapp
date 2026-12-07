package core

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"
)

// TestDownloadRealFailedEpisodes 用真实下载队列把失败的分集重新下回来。
// 仅当 HG_REAL_DL=1 时运行，会写入真实的下载目录。
func TestDownloadRealFailedEpisodes(t *testing.T) {
	if os.Getenv("HG_REAL_DL") != "1" {
		t.Skip("set HG_REAL_DL=1 to run real download")
	}
	const series = "7696063519455726617"
	first, last := 9, 16
	if value := os.Getenv("HG_REAL_FIRST"); value != "" {
		if parsed, err := jsonNumber(value); err == nil {
			first = parsed
		}
	}
	if value := os.Getenv("HG_REAL_LAST"); value != "" {
		if parsed, err := jsonNumber(value); err == nil {
			last = parsed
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

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	detail, err := engine.downloader.hongguoAppDetail(ctx, series)
	if err != nil {
		t.Fatalf("详情失败: %v", err)
	}
	t.Logf("目标：《%s》共 %d 集", detail.Drama.Title, len(detail.Chapters))
	if last > len(detail.Chapters) {
		last = len(detail.Chapters)
	}

	raw, err := json.Marshal(detail.Drama)
	if err != nil {
		t.Fatal(err)
	}
	var drama nativeDrama
	if err := json.Unmarshal(raw, &drama); err != nil {
		t.Fatal(err)
	}

	entries := make([]nativeDownloadEpisode, 0, last-first+1)
	for index := first; index <= last; index++ {
		entries = append(entries, nativeDownloadEpisode{Chapter: detail.Chapters[index-1], Index: index})
	}
	added, err := engine.downloads.enqueueContext(ctx, nativeInput{
		Drama: drama, Entries: entries, Quality: 1080, Force: true,
	})
	if err != nil {
		t.Fatalf("入队失败: %v", err)
	}
	t.Logf("已入队 %d 集（第 %d-%d 集）", added, first, last)

	total := last - first + 1
	deadline := time.Now().Add(20 * time.Minute)
	lastDone := -1
	for time.Now().Before(deadline) {
		snapshot, err := engine.downloads.snapshot()
		if err != nil {
			t.Fatalf("读取队列失败: %v", err)
		}
		done, failed := 0, 0
		for _, job := range snapshot {
			if job.Drama.ID != drama.ID || job.Index < first || job.Index > last {
				continue
			}
			switch job.State {
			case "completed":
				done++
			case "failed":
				failed++
			}
		}
		if done != lastDone {
			t.Logf("进度：完成 %d/%d，失败 %d", done, total, failed)
			lastDone = done
		}
		if done+failed >= total {
			t.Logf("全部结束：完成 %d，失败 %d", done, failed)
			break
		}
		time.Sleep(3 * time.Second)
	}
	snapshot, _ := engine.downloads.snapshot()
	for _, job := range snapshot {
		if job.Drama.ID != drama.ID || job.Index < first || job.Index > last {
			continue
		}
		t.Logf("第 %d 集 -> %s %dMB %dp %s", job.Index, job.State, job.Bytes/1024/1024, job.ActualQuality, job.Error)
	}
}

func jsonNumber(value string) (int, error) {
	var parsed int
	err := json.Unmarshal([]byte(value), &parsed)
	return parsed, err
}
