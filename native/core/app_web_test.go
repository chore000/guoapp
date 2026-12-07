package core

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestNativeWebServerLifecycle(t *testing.T) {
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
	started, err := engine.startNativeWeb(nativeWebOptions{Port: 18977})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	values, ok := started.(map[string]any)
	if !ok || values["running"] != true {
		t.Fatalf("start payload: %v", started)
	}
	if items, ok := values["addresses"].([]string); !ok || len(items) == 0 {
		t.Fatalf("addresses: %v", values["addresses"])
	}
	defer engine.stopNativeWeb()

	get := func(path string) (int, string) {
		response, err := http.Get("http://127.0.0.1:18977" + path)
		if err != nil {
			t.Fatalf("get %s: %v", path, err)
		}
		defer response.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		return response.StatusCode, string(body)
	}
	if code, body := get("/"); code != http.StatusOK || !strings.Contains(body, "tabbar") {
		t.Fatalf("index %d: %s", code, body)
	}
	if code, _ := get("/app.js"); code != http.StatusOK {
		t.Fatalf("app.js %d", code)
	}
	if code, body := get("/api/hello"); code != http.StatusOK || !strings.Contains(body, "sources") {
		t.Fatalf("hello %d: %s", code, body)
	}
	post := func(payload string) (int, string) {
		response, err := http.Post("http://127.0.0.1:18977/api/invoke", "application/json", strings.NewReader(payload))
		if err != nil {
			t.Fatalf("post: %v", err)
		}
		defer response.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		return response.StatusCode, string(body)
	}
	// 白名单内的能力可以透传。
	if code, body := post(`{"action":"categories","source":"hongguo"}`); code != http.StatusOK || !strings.Contains(body, `"items"`) {
		t.Fatalf("categories %d: %s", code, body)
	}
	// 目录迁移等敏感操作不允许通过网页访问。
	for _, action := range []string{"moveDownloads", "saveResourceSettings", "enqueueDownloads", "lan"} {
		if code, _ := post(`{"action":"` + action + `"}`); code != http.StatusForbidden {
			t.Fatalf("%s: expected 403, got %d", action, code)
		}
	}
	status, err := engine.nativeWeb(nil, "status", nativeWebOptions{})
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if values, ok := status.(map[string]any); !ok || values["running"] != true {
		t.Fatalf("status payload: %v", status)
	}
	engine.stopNativeWeb()
	stopped, err := engine.nativeWeb(nil, "status", nativeWebOptions{})
	if err != nil {
		t.Fatalf("status after stop: %v", err)
	}
	if values, ok := stopped.(map[string]any); !ok || values["running"] != false {
		t.Fatalf("status after stop: %v", stopped)
	}
}

func TestNativeWebParseRange(t *testing.T) {
	cases := []struct {
		header string
		total  int64
		start  int64
		end    int64
		ranged bool
	}{
		{"", 100, 0, -1, false},
		{"bytes=0-", 100, 0, 99, true},
		{"bytes=10-20", 100, 10, 20, true},
		{"bytes=90-", 100, 90, 99, true},
		{"bytes=0-999", 100, 0, 999, true},
		{"items=0-9", 100, 0, -1, false},
	}
	for _, item := range cases {
		start, end, ranged := nativeWebParseRange(item.header, item.total)
		if start != item.start || end != item.end || ranged != item.ranged {
			t.Fatalf("%q: got %d %d %v", item.header, start, end, ranged)
		}
	}
}
