package core

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	fhttp "github.com/bogdanfinn/fhttp"
	tlsclient "github.com/bogdanfinn/tls-client"
	"github.com/bogdanfinn/tls-client/profiles"
)

// TestProbeHongguoTLSFingerprint 验证取流空包是否由客户端 TLS/HTTP2 指纹决定：
// 同一份签名与请求体，分别用 Go 默认栈与 Chrome 指纹（tls-client）发出，比较响应。
//
//	HG_PROBE_TLS=1 go test ./core/ -run TestProbeHongguoTLSFingerprint -v
func TestProbeHongguoTLSFingerprint(t *testing.T) {
	if os.Getenv("HG_PROBE_TLS") != "1" {
		t.Skip("set HG_PROBE_TLS=1 to compare TLS fingerprints")
	}
	videoID := os.Getenv("HG_PROBE_VID")
	if videoID == "" {
		videoID = "7700158026468035646"
	}
	deviceID, installID := "3731082099830167", "709657626161795"
	profile := hgProbeProfile{name: "tls", version: "74132", ua: hgProbeUA74132, gzipBody: true}
	body, err := hongguoVideoModelBatchPayload([]string{videoID})
	if err != nil {
		t.Fatal(err)
	}
	paths := []string{
		"/novel/player/multi_video_model/preload/v1",
		"/novel/player/multi_video_model/player/v1",
	}

	judge := func(raw []byte) string {
		if len(raw) == 0 {
			return "空包"
		}
		text := string(raw)
		if strings.Contains(text, videoID) {
			return "含本集数据"
		}
		return "有响应无本集"
	}

	// 1. Go 默认栈
	for _, path := range paths {
		address, headers, payload := hgProbeBuild(hongguoAppBaseURL+path, body, deviceID, installID, profile)
		request, err := http.NewRequest(http.MethodPost, address, bytes.NewReader(payload))
		if err != nil {
			t.Fatal(err)
		}
		for key, value := range headers {
			request.Header.Set(key, value)
		}
		client := &http.Client{Timeout: 25 * time.Second}
		response, err := client.Do(request)
		if err != nil {
			t.Logf("[Go] %-40s 错误: %v", strings.TrimPrefix(path, "/novel/player/multi_video_model/"), err)
			continue
		}
		raw, _ := io.ReadAll(io.LimitReader(response.Body, 8<<20))
		response.Body.Close()
		t.Logf("[Go默认栈 ] %-22s HTTP %d %8dB %s", strings.TrimPrefix(path, "/novel/player/multi_video_model/"), response.StatusCode, len(raw), judge(raw))
		time.Sleep(1200 * time.Millisecond)
	}

	// 2. Chrome 指纹
	client, err := tlsclient.NewHttpClient(tlsclient.NewNoopLogger(),
		tlsclient.WithClientProfile(profiles.Chrome_150),
		tlsclient.WithRandomTLSExtensionOrder(),
		tlsclient.WithDisableHttp3(),
		tlsclient.WithNotFollowRedirects(),
		tlsclient.WithTimeoutSeconds(30),
		tlsclient.WithCookieJar(tlsclient.NewCookieJar()),
	)
	if err != nil {
		t.Fatalf("tls-client 初始化失败: %v", err)
	}
	for _, path := range paths {
		address, headers, payload := hgProbeBuild(hongguoAppBaseURL+path, body, deviceID, installID, profile)
		upstream, err := fhttp.NewRequest(http.MethodPost, address, bytes.NewReader(payload))
		if err != nil {
			t.Fatal(err)
		}
		for key, value := range headers {
			upstream.Header.Set(key, value)
		}
		upstream.Header.Set("sec-ch-ua", `"Chromium";v="150", "Google Chrome";v="150", "Not_A Brand";v="24"`)
		upstream.Header.Set("sec-ch-ua-mobile", "?0")
		upstream.Header.Set("sec-ch-ua-platform", `"Windows"`)
		response, err := client.Do(upstream)
		if err != nil {
			t.Logf("[Chrome ] %-22s 错误: %v", strings.TrimPrefix(path, "/novel/player/multi_video_model/"), err)
			continue
		}
		raw, _ := io.ReadAll(io.LimitReader(response.Body, 8<<20))
		response.Body.Close()
		t.Logf("[Chrome指纹] %-22s HTTP %d %8dB %s", strings.TrimPrefix(path, "/novel/player/multi_video_model/"), response.StatusCode, len(raw), judge(raw))
		if len(raw) > 0 {
			var decoded map[string]any
			if json.Unmarshal(raw, &decoded) == nil {
				t.Logf("   顶层键: %v", func() []string {
					keys := make([]string, 0, len(decoded))
					for key := range decoded {
						keys = append(keys, key)
					}
					return keys
				}())
			}
		}
		time.Sleep(1500 * time.Millisecond)
	}
}
