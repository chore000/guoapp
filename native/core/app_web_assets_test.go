package core

import (
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
)

func TestNativeWebAssets(t *testing.T) {
	engine, err := newNativeEngine(t.TempDir())
	if err != nil {
		t.Fatalf("engine: %v", err)
	}
	nativeState.Lock()
	nativeState.engine = engine
	nativeState.Unlock()
	defer func() {
		nativeState.Lock()
		nativeState.engine = nil
		nativeState.Unlock()
	}()
	if _, err := engine.startNativeWeb(nativeWebOptions{Port: 18981}); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer engine.stopNativeWeb()

	get := func(path string) (int, string, string) {
		resp, err := http.Get("http://127.0.0.1:18981" + path)
		if err != nil {
			t.Fatalf("get %s: %v", path, err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 200000))
		return resp.StatusCode, resp.Header.Get("Content-Type"), string(body)
	}
	for _, path := range []string{"/", "/app.js", "/styles.css", "/manifest.json", "/icon.svg", "/api/library"} {
		code, ctype, body := get(path)
		t.Logf("%-16s %d %-32s %d bytes", path, code, ctype, len(body))
		if code != 200 {
			t.Fatalf("%s -> %d", path, code)
		}
		if path == "/" {
			for _, needle := range []string{"tabbar", "episodeSheet", "manifest.json", "suggest", `data-tab="rank"`, `data-tab="history"`} {
				if !strings.Contains(body, needle) {
					t.Fatalf("index.html 缺少 %s", needle)
				}
			}
			// 顶部不再出现应用名
			if strings.Contains(body, "镇国剑") {
				t.Fatal("index.html 仍含应用名")
			}
		}
		if path == "/app.js" {
			for _, needle := range []string{"openEpisodeSheet", "renderLibrary", "renderContinueWatching", "recordProgress", "renderRanking", "renderQuickBoards", "renderDownloads"} {
				if !strings.Contains(body, needle) {
					t.Fatalf("app.js 缺少 %s", needle)
				}
			}
		}
	}
}

// 下载管理接口：列表只返回网页端任务，非法剧集必须被拒。
func TestNativeWebDownloadsAPI(t *testing.T) {
	engine, err := newNativeEngine(t.TempDir())
	if err != nil {
		t.Fatalf("engine: %v", err)
	}
	nativeState.Lock()
	previous := nativeState.engine
	nativeState.engine = engine
	nativeState.Unlock()
	defer func() {
		nativeState.Lock()
		nativeState.engine = previous
		nativeState.Unlock()
	}()
	if _, err := engine.startNativeWeb(nativeWebOptions{Port: 18982}); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer engine.stopNativeWeb()

	response, err := http.Get("http://127.0.0.1:18982/api/downloads")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	body, _ := io.ReadAll(io.LimitReader(response.Body, 8192))
	response.Body.Close()
	if response.StatusCode != 200 || !strings.Contains(string(body), `"items"`) {
		t.Fatalf("downloads %d: %s", response.StatusCode, body)
	}

	bad := strings.NewReader(`{"drama":{"id":"nope:1"},"chapter":{"id":"nope:1:1"},"index":1}`)
	response, err = http.Post("http://127.0.0.1:18982/api/downloads", "application/json", bad)
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("非法剧集应返回 400，实际 %d", response.StatusCode)
	}

	// 取消接口必须要求任务编号。
	response, err = http.Post("http://127.0.0.1:18982/api/download/cancel", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatalf("cancel: %v", err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("缺少编号应返回 400，实际 %d", response.StatusCode)
	}
}

// 没有 ffmpeg 时必须明确报错，而不是静默卡住。
func TestNativeWebTranscoderWithoutFFmpeg(t *testing.T) {
	previous, had := os.LookupEnv("ZGJ_FFMPEG")
	os.Unsetenv("ZGJ_FFMPEG")
	defer func() {
		if had {
			os.Setenv("ZGJ_FFMPEG", previous)
		}
	}()
	if nativeFFmpegPath() != "" {
		t.Skip("当前目录恰好存在 ffmpeg.exe，跳过")
	}
	transcoder := newNativeWebTranscoder(t.TempDir())
	if _, _, err := transcoder.prepare(nativePlan{URL: "x.mp4", Key: "00", Local: true}); err == nil {
		t.Fatal("缺少 ffmpeg 时应返回错误")
	}
}

// 取消接口：非法动作与空请求必须被拒，批量取消不能误伤已完成任务。
func TestNativeWebDownloadCancelActions(t *testing.T) {
	engine, err := newNativeEngine(t.TempDir())
	if err != nil {
		t.Fatalf("engine: %v", err)
	}
	nativeState.Lock()
	previous := nativeState.engine
	nativeState.engine = engine
	nativeState.Unlock()
	defer func() {
		nativeState.Lock()
		nativeState.engine = previous
		nativeState.Unlock()
	}()
	if _, err := engine.startNativeWeb(nativeWebOptions{Port: 18983}); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer engine.stopNativeWeb()

	post := func(body string) int {
		response, err := http.Post("http://127.0.0.1:18983/api/download/cancel", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatalf("post: %v", err)
		}
		response.Body.Close()
		return response.StatusCode
	}
	if code := post(`{"id":"x","action":"nuke"}`); code != http.StatusBadRequest {
		t.Fatalf("非法动作应 400，实际 %d", code)
	}
	if code := post(`{}`); code != http.StatusBadRequest {
		t.Fatalf("空请求应 400，实际 %d", code)
	}
	if code := post(`{"all":true}`); code != http.StatusOK {
		t.Fatalf("批量取消空队列应 200，实际 %d", code)
	}
}
