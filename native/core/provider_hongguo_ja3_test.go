package core

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	utls "github.com/bogdanfinn/utls"
)

// 抓包里的 Cronet 扩展顺序：SNI(0) → EMS(23) → renegotiation(65281) → curves(10) →
// points(11) → session_ticket(35) → ALPN(16) → status_request(5) → sig_algs(13) →
// SCT(18) → key_share(51) → psk_modes(45) → supported_versions(43) →
// compress_certificate(27) → ALPS(17513) → padding(21)。
func TestHongguoCronetSpecMatchesCapture(t *testing.T) {
	spec := hongguoCronetSpec()
	if len(spec.CipherSuites) != 15 {
		t.Fatalf("套件数应为 15，实际 %d", len(spec.CipherSuites))
	}
	if spec.CipherSuites[0] != 4865 || spec.CipherSuites[1] != 4866 || spec.CipherSuites[2] != 4867 {
		t.Fatalf("TLS1.3 套件应排在最前: %v", spec.CipherSuites[:3])
	}
	want := []uint16{0, 23, 65281, 10, 11, 35, 16, 5, 13, 18, 51, 45, 43, 27, 17513, 21}
	if len(spec.Extensions) != len(want) {
		t.Fatalf("扩展数应为 %d，实际 %d", len(want), len(spec.Extensions))
	}
	for index, extension := range spec.Extensions {
		if id := extensionID(extension); id != want[index] {
			t.Fatalf("第 %d 个扩展应为 %d，实际 %d", index, want[index], id)
		}
	}
	if spec.TLSVersMax != utls.VersionTLS13 || spec.TLSVersMin != utls.VersionTLS12 {
		t.Fatal("版本范围应与抓包一致（TLS1.2–1.3）")
	}
}

func extensionID(extension utls.TLSExtension) uint16 {
	// ApplyPreset 之后扩展会带 Id；这里直接读各扩展的结构体常量。
	switch extension.(type) {
	case *utls.SNIExtension:
		return 0
	case *utls.ExtendedMasterSecretExtension:
		return 23
	case *utls.RenegotiationInfoExtension:
		return 65281
	case *utls.SupportedCurvesExtension:
		return 10
	case *utls.SupportedPointsExtension:
		return 11
	case *utls.SessionTicketExtension:
		return 35
	case *utls.ALPNExtension:
		return 16
	case *utls.StatusRequestExtension:
		return 5
	case *utls.SignatureAlgorithmsExtension:
		return 13
	case *utls.SCTExtension:
		return 18
	case *utls.KeyShareExtension:
		return 51
	case *utls.PSKKeyExchangeModesExtension:
		return 45
	case *utls.SupportedVersionsExtension:
		return 43
	case *utls.UtlsCompressCertExtension:
		return 27
	case *utls.GenericExtension:
		return 17513
	case *utls.UtlsPaddingExtension:
		return 21
	default:
		return 0
	}
}

func TestHongguoAPIHostMatching(t *testing.T) {
	cases := map[string]bool{
		"api5-sinfnormal.fqnovel.com":     true,
		"api5-normal-sinfonlineb.fqnovel.com": true,
		"log5-applog-lq.fqnovel.com":      true,
		"fqnovel.com":                     true,
		"novel.snssdk.com":                false,
		"fqnovel.com.evil.test":           false,
		"www.hongguo.com":                 false,
	}
	for host, want := range cases {
		if got := isHongguoAPIHost(host); got != want {
			t.Fatalf("isHongguoAPIHost(%q) = %v，期望 %v", host, got, want)
		}
	}
}

// Cookie 落盘 + 按域名回放：注册/取流下发的会话态要带到后续请求上。
func TestHongguoSessionCookieRoundTrip(t *testing.T) {
	directory := t.TempDir()
	hongguoSession.setDirectory(directory)
	t.Cleanup(func() { hongguoSession.setDirectory("") })

	request, _ := http.NewRequest(http.MethodPost, "https://api5-sinfnormal.fqnovel.com/novel/player/multi_video_model/v1/", nil)
	response := &http.Response{
		Header: http.Header{
			"Set-Cookie": []string{
				"install_id=7045123; Domain=.fqnovel.com; Path=/; Max-Age=86400",
				"store-region=cn; Path=/",
			},
		},
		Request: request,
	}
	hongguoSession.absorb(response)

	names := hongguoCookieNames()
	if len(names) != 2 {
		t.Fatalf("应记录两个 Cookie，实际 %v", names)
	}

	next, _ := http.NewRequest(http.MethodPost, "https://api5-normal-sinfonlineb.fqnovel.com/novel/player/video_detail/v1/", nil)
	hongguoSession.apply(next)
	cookie := next.Header.Get("Cookie")
	if !strings.Contains(cookie, "install_id=7045123") {
		t.Fatalf("父域 Cookie 应回放到同域请求，实际 %q", cookie)
	}
	if strings.Contains(cookie, "store-region=cn") {
		// 无 Domain 的 Cookie 是 host-only，只回放给原域名。
		t.Fatalf("host-only Cookie 不应跨域回放，实际 %q", cookie)
	}

	// 重启后仍然可用：从磁盘恢复。
	hongguoSession.setDirectory(directory)
	reloaded, _ := http.NewRequest(http.MethodPost, "https://api5-sinfnormal.fqnovel.com/novel/player/video_detail/v1/", nil)
	hongguoSession.apply(reloaded)
	if !strings.Contains(reloaded.Header.Get("Cookie"), "install_id=7045123") {
		t.Fatal("Cookie 应从 hongguo-session.json 恢复")
	}

	// 过期即清理。
	hongguoSession.mu.Lock()
	for key, entry := range hongguoSession.entries {
		entry.Expires = time.Now().Add(-time.Minute).Unix()
		hongguoSession.entries[key] = entry
	}
	hongguoSession.mu.Unlock()
	expired, _ := http.NewRequest(http.MethodPost, "https://api5-sinfnormal.fqnovel.com/novel/player/video_model/v1/", nil)
	hongguoSession.apply(expired)
	if cookie := expired.Header.Get("Cookie"); cookie != "" {
		t.Fatalf("过期 Cookie 不应再发送，实际 %q", cookie)
	}
}

// 关闭开关后必须退回 Go 传输层，方便做前后对照。
func TestHongguoRouteTransportRespectsSwitch(t *testing.T) {
	var base int
	transport := newHongguoRouteTransport(roundTripFunc(func(*http.Request) (*http.Response, error) {
		base++
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	}), nil)

	request, _ := http.NewRequest(http.MethodPost, "https://api5-sinfnormal.fqnovel.com/novel/player/multi_video_model/v1/", nil)
	hongguoTLSDisabled.Store(true)
	defer hongguoTLSDisabled.Store(false)
	if _, err := transport.RoundTrip(request); err != nil {
		t.Fatal(err)
	}
	if base != 1 {
		t.Fatal("关闭开关后应直接走底层传输")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (function roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return function(request)
}

// 端到端验证指纹通道本身能跑通：uTLS 握手 + HTTP/2 协商 + 请求响应。
func TestHongguoRouteTransportSpeaksHTTP2OverUTLS(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.ProtoMajor != 2 {
			t.Errorf("期望 HTTP/2，实际 %s", request.Proto)
		}
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"Code":0}`))
	}))
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()

	transport := &hongguoRouteTransport{base: http.DefaultTransport, insecure: true}
	request, err := http.NewRequest(http.MethodPost, server.URL+"/novel/player/multi_video_model/v1/", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	response, err := transport.httpClient().Do(request)
	if err != nil {
		t.Fatalf("uTLS 通道建连失败: %v", err)
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(response.Body)
	if response.StatusCode != http.StatusOK || !strings.Contains(string(body), "Code") {
		t.Fatalf("响应异常: %d %s", response.StatusCode, body)
	}
	if response.ProtoMajor != 2 {
		t.Fatalf("应协商到 HTTP/2，实际 %s", response.Proto)
	}
}
