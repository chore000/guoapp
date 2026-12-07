package core

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 本机已下载的成品被网页端直接引用时：只读托管、内容完整、清理时不得删除原文件。
func TestNativeWebMediaAdoptLocalFile(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "第01集.mp4")
	payload := []byte("0123456789abcdef-local-file")
	if err := os.WriteFile(source, payload, 0o644); err != nil {
		t.Fatalf("write source: %v", err)
	}
	cache := newNativeWebMediaCache(filepath.Join(dir, "web-media"))

	item, err := cache.adopt(nativePlan{URL: source, Local: true, Quality: 720})
	if err != nil {
		t.Fatalf("adopt: %v", err)
	}
	if !strings.HasPrefix(item.token, "local-") {
		t.Fatalf("unexpected token %q", item.token)
	}
	written, total, done, failErr := item.snapshot()
	if failErr != nil || !done {
		t.Fatalf("state = %v done=%v", failErr, done)
	}
	if total != int64(len(payload)) || written != total {
		t.Fatalf("size written=%d total=%d want %d", written, total, len(payload))
	}

	// 同一文件重复打开应复用同一条目，避免堆积。
	again, err := cache.adopt(nativePlan{URL: source, Local: true, Quality: 720})
	if err != nil || again.token != item.token {
		t.Fatalf("reuse = %v %v", again, err)
	}

	// 人为让条目过期后清理，条目应被移除，但本地下载文件必须原样保留。
	item.lastUsed = time.Now().Add(-2 * nativeWebMediaTTL)
	cache.mu.Lock()
	cache.pruneLocked()
	cache.mu.Unlock()
	if cache.get(item.token) != nil {
		t.Fatal("过期条目应被清理")
	}
	if _, err := os.Stat(source); err != nil {
		t.Fatalf("本地已下载文件被误删: %v", err)
	}
}

func TestNativeWebMediaAdoptRejectsMissing(t *testing.T) {
	dir := t.TempDir()
	cache := newNativeWebMediaCache(filepath.Join(dir, "web-media"))
	if _, err := cache.adopt(nativePlan{URL: filepath.Join(dir, "missing.mp4"), Local: true}); err == nil {
		t.Fatal("缺失文件应返回错误")
	}
	if _, err := cache.adopt(nativePlan{URL: dir, Local: true}); err == nil {
		t.Fatal("目录不应被当作播放文件")
	}
}

// 端到端：本机已下载的分集，网页端 /api/ready 能列出、/api/media 直接给本地文件。
func TestNativeWebLocalFirstFlow(t *testing.T) {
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

	drama := nativeDrama{ID: "hongguo:9527", Source: sourceHongguo, Title: "本地优先测试"}
	chapter := Chapter{ID: "hongguo:9527:1", Source: sourceHongguo, Title: "第1集"}
	jobID := nativeDownloadID(drama.ID, 1)
	directory := filepath.Join(engine.downloads.root, jobID)
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	payload := []byte("LOCAL-MP4-PAYLOAD-0123456789")
	if err := os.WriteFile(filepath.Join(directory, "ep01.mp4"), payload, 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	engine.downloads.mu.Lock()
	engine.downloads.jobs[jobID] = &nativeDownloadRecord{
		nativeDownloadJob: nativeDownloadJob{
			ID: jobID, Drama: drama, Chapter: chapter, Index: 1, State: "completed",
			Bytes: int64(len(payload)), ActualQuality: 720, Created: time.Now().UnixMilli(),
		},
		File: "ep01.mp4",
	}
	engine.downloads.mu.Unlock()

	if _, err := engine.startNativeWeb(nativeWebOptions{Port: 18978}); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer engine.stopNativeWeb()

	get := func(path string) (int, string) {
		response, err := http.Get("http://127.0.0.1:18978" + path)
		if err != nil {
			t.Fatalf("get %s: %v", path, err)
		}
		defer response.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(response.Body, 8192))
		return response.StatusCode, string(body)
	}
	if code, body := get("/api/ready?drama=" + url.QueryEscape(drama.ID)); code != 200 || !strings.Contains(body, `"index":1`) {
		t.Fatalf("ready %d: %s", code, body)
	}

	openPayload, _ := json.Marshal(map[string]any{"drama": drama, "chapter": chapter, "index": 1})
	response, err := http.Post("http://127.0.0.1:18978/api/media", "application/json", bytes.NewReader(openPayload))
	if err != nil {
		t.Fatalf("media: %v", err)
	}
	body, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
	response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatalf("media %d: %s", response.StatusCode, body)
	}
	var opened struct {
		Data struct {
			Mode  string `json:"mode"`
			URL   string `json:"url"`
			Local bool   `json:"local"`
			Total int64  `json:"total"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &opened); err != nil {
		t.Fatalf("parse: %v", err)
	}
	if !opened.Data.Local || opened.Data.Mode != "cache" || opened.Data.Total != int64(len(payload)) {
		t.Fatalf("unexpected media payload: %s", body)
	}
	code, content := get(opened.Data.URL)
	if code != 200 || content != string(payload) {
		t.Fatalf("local file %d: %q", code, content)
	}
}

// 端到端：本机 HLS 成品（m3u8 + 分片 + 本地 key）能被网页端直接播放。
func TestNativeWebLocalHLSFlow(t *testing.T) {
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

	drama := nativeDrama{ID: "hongguo:7788", Source: sourceHongguo, Title: "本地 HLS 测试"}
	chapter := Chapter{ID: "hongguo:7788:1", Source: sourceHongguo, Title: "第1集"}
	jobID := nativeDownloadID(drama.ID, 1)
	directory := filepath.Join(engine.downloads.root, jobID)
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	playlist := "#EXTM3U\n#EXT-X-VERSION:3\n" +
		"#EXT-X-KEY:METHOD=AES-128,URI=\"abc.key\",IV=0x00112233445566778899aabbccddeeff\n" +
		"#EXTINF:5.200,\nseg1.ts\n#EXT-X-ENDLIST\n"
	if err := os.WriteFile(filepath.Join(directory, "index.m3u8"), []byte(playlist), 0o644); err != nil {
		t.Fatalf("m3u8: %v", err)
	}
	keyBytes := []byte("0123456789abcdef")
	if err := os.WriteFile(filepath.Join(directory, "abc.key"), keyBytes, 0o644); err != nil {
		t.Fatalf("key: %v", err)
	}
	segment := []byte("TS-SEGMENT-BYTES")
	if err := os.WriteFile(filepath.Join(directory, "seg1.ts"), segment, 0o644); err != nil {
		t.Fatalf("segment: %v", err)
	}
	engine.downloads.mu.Lock()
	engine.downloads.jobs[jobID] = &nativeDownloadRecord{
		nativeDownloadJob: nativeDownloadJob{
			ID: jobID, Drama: drama, Chapter: chapter, Index: 1, State: "completed",
			Bytes: 4096, Created: time.Now().UnixMilli(),
		},
		File: "index.m3u8",
	}
	engine.downloads.mu.Unlock()

	if _, err := engine.startNativeWeb(nativeWebOptions{Port: 18980}); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer engine.stopNativeWeb()

	openPayload, _ := json.Marshal(map[string]any{"drama": drama, "chapter": chapter, "index": 1})
	response, err := http.Post("http://127.0.0.1:18980/api/media", "application/json", bytes.NewReader(openPayload))
	if err != nil {
		t.Fatalf("media: %v", err)
	}
	body, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
	response.Body.Close()
	var opened struct {
		Data struct {
			Mode string `json:"mode"`
			URL  string `json:"url"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &opened); err != nil || opened.Data.Mode != "localhls" {
		t.Fatalf("unexpected media payload: %s", body)
	}
	fetch := func(path string) (int, string) {
		res, err := http.Get("http://127.0.0.1:18980" + path)
		if err != nil {
			t.Fatalf("get %s: %v", path, err)
		}
		defer res.Body.Close()
		payload, _ := io.ReadAll(io.LimitReader(res.Body, 8192))
		return res.StatusCode, string(payload)
	}
	code, manifest := fetch(opened.Data.URL)
	if code != 200 || !strings.Contains(manifest, "/api/hls/") || strings.Contains(manifest, `URI="abc.key"`) {
		t.Fatalf("manifest %d: %s", code, manifest)
	}
	base := strings.TrimSuffix(opened.Data.URL, "/index.m3u8")
	if code, content := fetch(base + "/seg1.ts"); code != 200 || content != string(segment) {
		t.Fatalf("segment %d: %q", code, content)
	}
	if code, content := fetch(base + "/abc.key"); code != 200 || content != string(keyBytes) {
		t.Fatalf("key %d: %q", code, content)
	}
	// 目录穿越必须被拒。
	if code, _ := fetch(base + "/..%2f..%2findex.json"); code == 200 {
		t.Fatal("路径穿越未被拒绝")
	}
}

// 源过滤：失败一次先保留（防抖动），连续两次才隐藏；自带多镜像的源始终可见。
func TestNativeWebVisibleSourcesFiltering(t *testing.T) {
	engine, err := newNativeEngine(t.TempDir())
	if err != nil {
		t.Fatalf("engine: %v", err)
	}
	web := &nativeWebServer{engine: engine}

	// 首次失败：仍然展示，避免一次抖动就把源藏掉。
	web.sourceOK = map[string]bool{sourceHongguo: false}
	web.sourceFails = map[string]int{sourceHongguo: 1}
	if !containsSource(web.visibleSources(), sourceHongguo) {
		t.Fatal("首次探测失败不应隐藏源")
	}
	// 连续两次失败：隐藏。
	web.sourceFails = map[string]int{sourceHongguo: 2}
	if containsSource(web.visibleSources(), sourceHongguo) {
		t.Fatal("连续两次失败应隐藏源")
	}
	// 恢复可达后重新出现。
	web.sourceOK[sourceHongguo] = true
	web.sourceFails = map[string]int{}
	if !containsSource(web.visibleSources(), sourceHongguo) {
		t.Fatal("恢复可达后应重新展示")
	}
}

func containsSource(items []map[string]any, id string) bool {
	for _, item := range items {
		if item["id"] == id {
			return true
		}
	}
	return false
}
