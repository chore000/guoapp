package core

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// 节点卡住不响应时必须按登记的其他线路切换，而不是让播放器一直等。
func TestNativeStreamFailsOverStalledNode(t *testing.T) {
	previousTimeout, previousLimit := nativeMediaAttemptTimeout, nativeMediaAttemptLimit
	nativeMediaAttemptTimeout = 200 * time.Millisecond
	nativeMediaAttemptLimit = 3
	defer func() {
		nativeMediaAttemptTimeout, nativeMediaAttemptLimit = previousTimeout, previousLimit
	}()

	release := make(chan struct{})
	defer close(release)
	var stalledHits, healthyHits atomic.Int32
	stalled := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		stalledHits.Add(1)
		select {
		case <-release:
		case <-request.Context().Done():
		}
	}))
	defer stalled.Close()
	healthy := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		healthyHits.Add(1)
		writer.Header().Set("Content-Type", "video/mp4")
		_, _ = io.WriteString(writer, "healthy-payload")
	}))
	defer healthy.Close()

	d := &Downloader{cfg: Config{dataDir: t.TempDir()}, client: &http.Client{}, limiter: newRequestLimiter(4, 0), providerHosts: map[string]string{}}
	stream, err := newNativeStreamServer(d)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.server.Close()
	primary := providerMedia{URL: stalled.URL + "/ep.mp4", Referer: "https://example.test/"}
	address, token := stream.nativeOpenWithFallbacks(primary, []providerMedia{primary, {URL: healthy.URL + "/ep.mp4", Referer: "https://example.test/"}})
	defer stream.nativeRelease(token)

	started := time.Now()
	response, err := http.Get(address)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(io.LimitReader(response.Body, 64))
	response.Body.Close()
	if err != nil || string(body) != "healthy-payload" {
		t.Fatalf("未切换到可用节点: %q %v", body, err)
	}
	if cost := time.Since(started); cost > 3*time.Second {
		t.Fatalf("切换耗时过长: %s", cost)
	}
	if stalledHits.Load() != 1 || healthyHits.Load() != 1 {
		t.Fatalf("节点尝试次数异常: stalled=%d healthy=%d", stalledHits.Load(), healthyHits.Load())
	}

	// 第二个分段请求应直接用已确认可用的节点。
	before := stalledHits.Load()
	second, err := http.Get(address)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, second.Body)
	second.Body.Close()
	if stalledHits.Load() != before {
		t.Fatalf("可用节点未被记住: stalled=%d", stalledHits.Load())
	}
}

// 5xx 的节点直接跳过，4xx 不切换（避免把无权限伪装成可播放）。
func TestNativeStreamFailsOverServerErrorOnly(t *testing.T) {
	previousTimeout := nativeMediaAttemptTimeout
	nativeMediaAttemptTimeout = 500 * time.Millisecond
	defer func() { nativeMediaAttemptTimeout = previousTimeout }()

	broken := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		http.Error(writer, "boom", http.StatusInternalServerError)
	}))
	defer broken.Close()
	healthy := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "video/mp4")
		_, _ = io.WriteString(writer, "ok")
	}))
	defer healthy.Close()

	d := &Downloader{cfg: Config{dataDir: t.TempDir()}, client: &http.Client{}, limiter: newRequestLimiter(4, 0), providerHosts: map[string]string{}}
	stream, err := newNativeStreamServer(d)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.server.Close()
	primary := providerMedia{URL: broken.URL + "/ep.mp4"}
	address, token := stream.nativeOpenWithFallbacks(primary, []providerMedia{{URL: healthy.URL + "/ep.mp4"}})
	defer stream.nativeRelease(token)
	response, err := http.Get(address)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(io.LimitReader(response.Body, 16))
	response.Body.Close()
	if response.StatusCode != http.StatusOK || strings.TrimSpace(string(body)) != "ok" {
		t.Fatalf("5xx 后未切换节点: %d %q", response.StatusCode, body)
	}
}
