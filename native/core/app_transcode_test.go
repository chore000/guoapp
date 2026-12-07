package core

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestTranscodeProgressValue(t *testing.T) {
	cases := []struct {
		line string
		want time.Duration
		ok   bool
	}{
		{line: "out_time_us=1200000", want: 1200 * time.Millisecond, ok: true},
		{line: "out_time_ms=500000", want: 500 * time.Millisecond, ok: true},
		{line: "out_time_us=-1", ok: false},
		{line: "out_time_us=abc", ok: false},
		{line: "progress=continue", ok: false},
		{line: "frame=12", ok: false},
	}
	for _, item := range cases {
		got, ok := transcodeProgressValue(item.line)
		if ok != item.ok || got != item.want {
			t.Fatalf("transcodeProgressValue(%q) = (%v, %v)，期望 (%v, %v)", item.line, got, ok, item.want, item.ok)
		}
	}
}

func TestTranscodeProgressReportsCachedFile(t *testing.T) {
	root := t.TempDir()
	cache := filepath.Join(root, "transcode")
	if err := os.MkdirAll(cache, 0o700); err != nil {
		t.Fatal(err)
	}
	restore := swapTranscodeService(cache, "http://127.0.0.1:1")
	defer restore()

	d := &Downloader{cfg: Config{dataDir: root}}
	if _, _, _, ok := d.transcodeProgress("7703618012053523481"); ok {
		t.Fatal("未转码的集不应报告进度")
	}
	if err := os.WriteFile(filepath.Join(cache, "7703618012053523481.mp4"), []byte("mp4"), 0o600); err != nil {
		t.Fatal(err)
	}
	state, percent, _, ok := d.transcodeProgress("7703618012053523481")
	if !ok || state != "done" || percent != 100 {
		t.Fatalf("已缓存集应报告 done/100，得到 %q %d %v", state, percent, ok)
	}
}

func TestTranscodeReclaimRemovesOrphansAndOldest(t *testing.T) {
	dir := t.TempDir()
	state := &transcodeState{dir: dir, pending: map[string]*transcodeCall{}, tasks: map[string]*transcodeTask{}}
	now := time.Now()

	// 崩溃残留：过期的 .src 该删，刚写的 .part 要留。
	old := filepath.Join(dir, "old.src")
	fresh := filepath.Join(dir, "fresh.part")
	for _, path := range []string{old, fresh} {
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	stale := now.Add(-2 * transcodeOrphanAge)
	if err := os.Chtimes(old, stale, stale); err != nil {
		t.Fatal(err)
	}

	// 超出数量上限时按修改时间淘汰最旧的，正在转码的那集保留。
	total := transcodeCacheLimitFiles + 5
	active := "active"
	for index := 0; index < total; index++ {
		name := active
		if index > 0 {
			name = "ep" + itoa(index)
		}
		path := filepath.Join(dir, name+".mp4")
		if err := os.WriteFile(path, []byte("mp4"), 0o600); err != nil {
			t.Fatal(err)
		}
		mod := now.Add(-time.Duration(total-index) * time.Minute)
		if err := os.Chtimes(path, mod, mod); err != nil {
			t.Fatal(err)
		}
	}
	state.pending[active] = &transcodeCall{done: make(chan struct{})}

	state.reclaimLocked(now)

	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatal("过期的 .src 残留应被回收")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatal("刚写入的 .part 不应被回收")
	}
	if _, err := os.Stat(filepath.Join(dir, active+".mp4")); err != nil {
		t.Fatal("正在转码的产物不应被淘汰")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	mp4 := 0
	for _, entry := range entries {
		if filepath.Ext(entry.Name()) == ".mp4" {
			mp4++
		}
	}
	if mp4 > transcodeCacheLimitFiles {
		t.Fatalf("缓存应压到 %d 集以内，实际 %d", transcodeCacheLimitFiles, mp4)
	}
}

// swapTranscodeService 让测试使用独立目录，结束后还原全局状态。
func swapTranscodeService(dir, base string) func() {
	saved := struct {
		base    string
		dir     string
		pending map[string]*transcodeCall
		tasks   map[string]*transcodeTask
		sem     chan struct{}
	}{
		base: transcodeService.base, dir: transcodeService.dir,
		pending: transcodeService.pending, tasks: transcodeService.tasks, sem: transcodeService.sem,
	}
	transcodeService.mu.Lock()
	transcodeService.base, transcodeService.dir = base, dir
	transcodeService.pending = map[string]*transcodeCall{}
	transcodeService.tasks = map[string]*transcodeTask{}
	transcodeService.sem = make(chan struct{}, 1)
	transcodeService.mu.Unlock()
	return func() {
		transcodeService.mu.Lock()
		transcodeService.base, transcodeService.dir = saved.base, saved.dir
		transcodeService.pending, transcodeService.tasks = saved.pending, saved.tasks
		transcodeService.sem = saved.sem
		transcodeService.mu.Unlock()
	}
}

func itoa(value int) string {
	if value == 0 {
		return "0"
	}
	digits := ""
	for value > 0 {
		digits = string(rune('0'+value%10)) + digits
		value /= 10
	}
	return digits
}
