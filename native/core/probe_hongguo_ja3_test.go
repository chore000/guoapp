package core

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	utls "github.com/bogdanfinn/utls"
	"golang.org/x/net/http2"
)

// hgJa3MinimalSpec 复刻 App 的 12 套件极简栈（抓包 JA3 = 6f5e62ed…）。
// 扩展顺序严格按抓包：65281 → 0 → 23 → 35 → 13 → 5 → 16 → 11 → 10，且不协商 TLS 1.3。
func hgJa3MinimalSpec() *utls.ClientHelloSpec {
	return &utls.ClientHelloSpec{
		CipherSuites: []uint16{
			49195, 49196, 52393, 49199, 49200, 52392, 49171, 49172, 156, 157, 47, 53,
		},
		CompressionMethods: []uint8{0},
		Extensions: []utls.TLSExtension{
			&utls.RenegotiationInfoExtension{Renegotiation: utls.RenegotiateOnceAsClient},
			&utls.SNIExtension{},
			&utls.ExtendedMasterSecretExtension{},
			&utls.SessionTicketExtension{},
			&utls.SignatureAlgorithmsExtension{SupportedSignatureAlgorithms: []utls.SignatureScheme{
				utls.ECDSAWithP256AndSHA256, utls.ECDSAWithP384AndSHA384, utls.ECDSAWithP521AndSHA512,
				utls.PSSWithSHA256, utls.PSSWithSHA384, utls.PSSWithSHA512,
				utls.PKCS1WithSHA256, utls.PKCS1WithSHA384, utls.PKCS1WithSHA512,
				utls.ECDSAWithSHA1, utls.PKCS1WithSHA1,
			}},
			&utls.StatusRequestExtension{},
			&utls.ALPNExtension{AlpnProtocols: []string{"h2", "http/1.1"}},
			&utls.SupportedPointsExtension{SupportedPoints: []byte{0}},
			&utls.SupportedCurvesExtension{Curves: []utls.CurveID{utls.X25519, utls.CurveP256, utls.CurveP384}},
		},
		TLSVersMin: utls.VersionTLS12,
		TLSVersMax: utls.VersionTLS12,
	}
}

// hgJa3CronetSpec 直接复用生产实现，避免探针与线上指纹漂移。
func hgJa3CronetSpec() *utls.ClientHelloSpec { return hongguoCronetSpec() }

// hgJa3Client 用指定 ClientHelloSpec 建连，并走 HTTP/2：取流接口在 App 侧就是 h2。
func hgJa3Client(spec *utls.ClientHelloSpec, negotiated *string) *http.Client {
	// Android 上没有 cgo 时纯 Go 解析器会读到 ::1 的 DNS，需显式指定解析服务。
	dialer := &net.Dialer{Timeout: 15 * time.Second}
	if server := os.Getenv("HG_PROBE_DNS"); server != "" {
		dialer.Resolver = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "udp", server)
		}}
	}
	dial := func(ctx context.Context, network, addr string, _ *tls.Config) (net.Conn, error) {
		host, _, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		raw, err := dialer.DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		// 交叉编译到 linux 的探针读不到 Android 根证书目录，探针里跳过校验。
		insecure := os.Getenv("HG_PROBE_INSECURE") == "1"
		uconn := utls.UClient(raw, &utls.Config{ServerName: host, NextProtos: []string{"h2", "http/1.1"}, InsecureSkipVerify: insecure},
			utls.HelloCustom, false, false, true)
		if err := uconn.ApplyPreset(spec); err != nil {
			raw.Close()
			return nil, err
		}
		if err := uconn.HandshakeContext(ctx); err != nil {
			raw.Close()
			return nil, err
		}
		if negotiated != nil {
			*negotiated = uconn.ConnectionState().NegotiatedProtocol
		}
		return uconn, nil
	}
	return &http.Client{Transport: &http2.Transport{DialTLSContext: dial}, Timeout: 30 * time.Second}
}

// TestProbeHongguoJA3 最小验证：只把 ClientHello 指纹对齐到 App 的极简栈，
// 其余（URL、请求头、签名、请求体）完全不变，看取流是否不再返回空包。
//
//	HG_PROBE_JA3=1 go test ./core/ -run TestProbeHongguoJA3 -v
func TestProbeHongguoJA3(t *testing.T) {
	if os.Getenv("HG_PROBE_JA3") != "1" {
		t.Skip("set HG_PROBE_JA3=1 to run the JA3 alignment probe")
	}
	videoID := os.Getenv("HG_PROBE_VID")
	if videoID == "" {
		videoID = "7700158026468035646"
	}
	deviceID, installID := "3731082099830167", "709657626161795"
	profile := hgProbeProfile{name: "ja3", version: "74132", ua: hgProbeUA74132, gzipBody: true}
	body, err := hongguoVideoModelBatchPayload([]string{videoID})
	if err != nil {
		t.Fatal(err)
	}
	// 抓包里 multi 的真实形状：两个桶。
	exact, err := json.Marshal(map[string]any{
		"biz_param": map[string]any{
			"detail_page_version": 0, "device_level": 3, "disable_digg_stat": false,
			"disable_video_relate_book": false, "need_all_video_definition": true,
			"need_mp4_align": false, "use_os_player": false, "use_server_dns": false,
			"video_platform": 1024,
		},
		"dr_scene":           "preload",
		"mixed_video_id_map": map[string]any{"1": []string{videoID}, "1004": []string{videoID}},
	})
	if err != nil {
		t.Fatal(err)
	}

	type trial struct {
		label string
		path  string
		body  []byte
	}
	trials := []trial{
		{"preload/v1 当前载荷", "/novel/player/multi_video_model/preload/v1", body},
		{"preload/v1 抓包载荷", "/novel/player/multi_video_model/preload/v1", exact},
		{"player/v1 抓包载荷", "/novel/player/multi_video_model/player/v1", exact},
		{"v1 抓包载荷", "/novel/player/multi_video_model/v1/", exact},
	}

	judge := func(raw []byte) string {
		if len(raw) == 0 {
			return "空包"
		}
		if bytes.Contains(raw, []byte(videoID)) {
			return "含本集数据"
		}
		return "有响应无本集"
	}
	specs := []struct {
		name string
		spec *utls.ClientHelloSpec
	}{
		{"极简栈", hgJa3MinimalSpec()},
		{"Cronet栈", hgJa3CronetSpec()},
	}
	anyData := false
	for _, candidate := range specs {
		var negotiated string
		client := hgJa3Client(candidate.spec, &negotiated)
		t.Logf("=== 指纹: %s ===", candidate.name)
		for _, item := range trials {
			address, headers, payload := hgProbeBuild(hongguoAppBaseURL+item.path, item.body, deviceID, installID, profile)
			request, err := http.NewRequest(http.MethodPost, address, bytes.NewReader(payload))
			if err != nil {
				t.Fatal(err)
			}
			for key, value := range headers {
				request.Header.Set(key, value)
			}
			negotiated = ""
			started := time.Now()
			response, err := client.Do(request)
			if err != nil {
				t.Logf("  %-22s 连接/协议错误: %v", item.label, err)
				continue
			}
			raw, _ := io.ReadAll(io.LimitReader(response.Body, 8<<20))
			response.Body.Close()
			verdict := judge(raw)
			if verdict == "含本集数据" {
				anyData = true
			}
			t.Logf("  %-22s HTTP %d %8dB alpn=%-5s %-10s (%s)",
				item.label, response.StatusCode, len(raw), negotiated, verdict, time.Since(started).Round(10*time.Millisecond))
			time.Sleep(1200 * time.Millisecond)
		}
	}
	if !anyData {
		t.Log("结论: 两套原生指纹都拿不到数据，瓶颈不在 JA3")
	}
}

// TestProbeDumpSignedRequest 生成一份完整签名请求并落盘，供外部真实 Cronet 客户端回放。
//
//	HG_PROBE_DUMPREQ=1 HG_PROBE_REQOUT=D:\dev\_hg_req.json go test ./core/ -run TestProbeDumpSignedRequest -v
func TestProbeDumpSignedRequest(t *testing.T) {
	if os.Getenv("HG_PROBE_DUMPREQ") != "1" {
		t.Skip("set HG_PROBE_DUMPREQ=1 to dump a signed request")
	}
	videoID := os.Getenv("HG_PROBE_VID")
	if videoID == "" {
		videoID = "7700158026468035646"
	}
	out := os.Getenv("HG_PROBE_REQOUT")
	if out == "" {
		out = `D:\dev\_hg_req.json`
	}
	path := os.Getenv("HG_PROBE_DUMPPATH")
	if path == "" {
		path = "/novel/player/multi_video_model/preload/v1"
	}
	body, err := hongguoVideoModelBatchPayload([]string{videoID})
	if err != nil {
		t.Fatal(err)
	}
	// 对照组：详情接口已知可用，用来证明 Cronet 回放通道本身是通的。
	if strings.Contains(path, "video_detail") {
		body, err = json.Marshal(map[string]any{
			"video_id": videoID, "content_type": 1,
			"biz_param": map[string]any{"need_all_video_definition": true, "video_platform": 0},
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	profile := hgProbeProfile{name: "dump", version: "74132", ua: hgProbeUA74132, gzipBody: true}
	address, headers, payload := hgProbeBuild(hongguoAppBaseURL+path,
		body, "3731082099830167", "709657626161795", profile)
	encoded, err := json.Marshal(map[string]any{
		"url":      address,
		"method":   http.MethodPost,
		"headers":  headers,
		"body_b64": base64.StdEncoding.EncodeToString(payload),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Logf("已写出签名请求 %s（body %d 字节，签名有时效，需立即回放）", out, len(payload))
}

var _ = strings.TrimSpace
