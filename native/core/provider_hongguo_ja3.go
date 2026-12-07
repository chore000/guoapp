package core

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	utls "github.com/bogdanfinn/utls"
	"golang.org/x/net/http2"
)

// 取流请求此前走 Go 默认 crypto/tls，而 UA 自称 `Cronet/TTNetVersion:…`。
// 「说是 App、握手却是 Go」是最容易被网关识别的一处特征，这里把 ClientHello
// 对齐到抓包里的 Cronet 栈（15 套件 / 16 扩展，JA3 = 1a863c1f…）。
//
// 这是实验性改动，留了两个开关便于对照：
//   - 环境变量 ZGJ_HONGGUO_TLS=go|0|off 关闭；
//   - 数据目录下 hongguo-tls.json 写 {"useGoTransport":true} 关闭。
// 关闭后自动退回 Go 传输层，其余逻辑完全不变。

const hongguoTLSConfigFile = "hongguo-tls.json"

// hongguoTLSDisabled 为真时使用 Go 默认传输层（对照组）。
var hongguoTLSDisabled atomic.Bool

// hongguoTLSFailures 统计连续建连失败次数，超过阈值就永久退回 Go 传输层。
var hongguoTLSFailures atomic.Int32

const hongguoTLSMaxFailures = 3

type hongguoTLSConfig struct {
	UseGoTransport bool `json:"useGoTransport"`
}

// loadHongguoTLSConfig 读取关闭开关；文件损坏或不存在时保持启用。
func loadHongguoTLSConfig(directory string) {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("ZGJ_HONGGUO_TLS"))) {
	case "go", "0", "off", "false":
		hongguoTLSDisabled.Store(true)
		return
	}
	if directory == "" {
		return
	}
	content, err := os.ReadFile(filepath.Join(directory, hongguoTLSConfigFile))
	if err != nil || len(content) == 0 {
		return
	}
	var config hongguoTLSConfig
	if json.Unmarshal(content, &config) == nil && config.UseGoTransport {
		hongguoTLSDisabled.Store(true)
	}
}

// hongguoCronetSpec 复刻抓包里的 Cronet/TTNet ClientHello：
// 15 个套件（含 TLS1.3 的 4865/4866/4867）、16 个扩展，含 key_share / psk_modes /
// supported_versions / compress_certificate / ALPS(17513) / padding。
func hongguoCronetSpec() *utls.ClientHelloSpec {
	return &utls.ClientHelloSpec{
		CipherSuites: []uint16{
			4865, 4866, 4867, 49195, 49199, 49196, 49200, 52393, 52392, 49171, 49172, 156, 157, 47, 53,
		},
		CompressionMethods: []uint8{0},
		Extensions: []utls.TLSExtension{
			&utls.SNIExtension{},
			&utls.ExtendedMasterSecretExtension{},
			&utls.RenegotiationInfoExtension{Renegotiation: utls.RenegotiateOnceAsClient},
			&utls.SupportedCurvesExtension{Curves: []utls.CurveID{utls.X25519, utls.CurveP256, utls.CurveP384}},
			&utls.SupportedPointsExtension{SupportedPoints: []byte{0}},
			&utls.SessionTicketExtension{},
			&utls.ALPNExtension{AlpnProtocols: []string{"h2", "http/1.1"}},
			&utls.StatusRequestExtension{},
			&utls.SignatureAlgorithmsExtension{SupportedSignatureAlgorithms: []utls.SignatureScheme{
				utls.ECDSAWithP256AndSHA256, utls.ECDSAWithP384AndSHA384, utls.ECDSAWithP521AndSHA512,
				utls.PSSWithSHA256, utls.PSSWithSHA384, utls.PSSWithSHA512,
				utls.PKCS1WithSHA256, utls.PKCS1WithSHA384, utls.PKCS1WithSHA512,
				utls.ECDSAWithSHA1, utls.PKCS1WithSHA1,
			}},
			&utls.SCTExtension{},
			&utls.KeyShareExtension{KeyShares: []utls.KeyShare{{Group: utls.X25519}}},
			&utls.PSKKeyExchangeModesExtension{Modes: []uint8{1}},
			&utls.SupportedVersionsExtension{Versions: []uint16{utls.VersionTLS13, utls.VersionTLS12}},
			&utls.UtlsCompressCertExtension{Algorithms: []utls.CertCompressionAlgo{utls.CertCompressionBrotli}},
			// ALPS(17513)：协议列表只有 h2，编码为 00 03 02 'h' '2'。
			&utls.GenericExtension{Id: 17513, Data: []byte{0x00, 0x03, 0x02, 0x68, 0x32}},
			&utls.UtlsPaddingExtension{GetPaddingLen: utls.BoringPaddingStyle},
		},
		TLSVersMin: utls.VersionTLS12,
		TLSVersMax: utls.VersionTLS13,
	}
}

// isHongguoAPIHost 判断是否红果签名接口域名（*.fqnovel.com）。
func isHongguoAPIHost(host string) bool {
	host = strings.ToLower(strings.TrimSpace(host))
	return host == "fqnovel.com" || strings.HasSuffix(host, ".fqnovel.com")
}

// hongguoRouteTransport 把红果接口请求交给 uTLS（Cronet 指纹 + HTTP/2），
// 其余请求原样交给下一层传输（浏览器指纹 / CDN 路由）。
type hongguoRouteTransport struct {
	base  http.RoundTripper
	proxy func(*http.Request) (*url.URL, error)
	// insecure 用于需要抓包/自签证书的环境（与 cfg.InsecureTLS 保持一致）。
	insecure bool
	record   func(diagnosticEvent)
	// 记录一次「已切换指纹」诊断，方便在日志里确认本次运行确实生效。
	logged sync.Once
	once   sync.Once
	client *http.Client
}

func newHongguoRouteTransport(base http.RoundTripper, downloader *Downloader) http.RoundTripper {
	transport := &hongguoRouteTransport{base: base}
	if downloader != nil {
		transport.insecure = downloader.cfg.InsecureTLS
		transport.record = downloader.recordDiagnostic
		transport.proxy = func(request *http.Request) (*url.URL, error) {
			if downloader.proxyRouter == nil {
				return nil, nil
			}
			return downloader.proxyRouter.proxy(request)
		}
	}
	return transport
}

func (transport *hongguoRouteTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if hongguoTLSDisabled.Load() || request == nil || request.URL == nil || !isHongguoAPIHost(request.URL.Hostname()) {
		return transport.base.RoundTrip(request)
	}
	// 走代理时无法复用 uTLS 的直连拨号，直接交给底层传输，保证代理设置不被绕过。
	if transport.proxy != nil {
		if proxy, err := transport.proxy(request); err != nil || proxy != nil {
			return transport.base.RoundTrip(request)
		}
	}
	response, err := transport.httpClient().Do(request)
	if err == nil {
		hongguoTLSFailures.Store(0)
		return response, nil
	}
	// 指纹通道本身不通（代理中间人、网络阻断 h2、证书问题）时不能把功能打死：
	// 退回 Go 传输层再试一次；连续失败就直接关掉指纹，直到下次启动。
	if request.GetBody == nil && request.Body != nil {
		return nil, err
	}
	if request.GetBody != nil {
		if body, replayErr := request.GetBody(); replayErr == nil {
			request.Body = body
		}
	}
	if failures := hongguoTLSFailures.Add(1); failures >= hongguoTLSMaxFailures && !hongguoTLSDisabled.Swap(true) {
		if transport.record != nil {
			transport.record(diagnosticEvent{
				Level:   "warn",
				Event:   "hongguo_tls_fallback",
				Message: fmt.Sprintf("指纹通道连续 %d 次建连失败，本次运行改回 Go 传输层：%v", failures, err),
			})
		}
	}
	return transport.base.RoundTrip(request)
}

// httpClient 懒创建：只有真正需要发红果请求时才建连接池。
func (transport *hongguoRouteTransport) httpClient() *http.Client {
	transport.once.Do(func() {
		dialer := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}
		dialTLS := func(ctx context.Context, network, address string, _ *tls.Config) (net.Conn, error) {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return nil, err
			}
			raw, err := dialer.DialContext(ctx, network, address)
			if err != nil {
				return nil, err
			}
			connection := utls.UClient(raw, &utls.Config{
				ServerName:         host,
				NextProtos:         []string{"h2", "http/1.1"},
				InsecureSkipVerify: transport.insecure,
			}, utls.HelloCustom, false, false, true)
			if err := connection.ApplyPreset(hongguoCronetSpec()); err != nil {
				raw.Close()
				return nil, err
			}
			if err := connection.HandshakeContext(ctx); err != nil {
				raw.Close()
				return nil, err
			}
			if protocol := connection.ConnectionState().NegotiatedProtocol; protocol != "h2" {
				raw.Close()
				return nil, fmt.Errorf("红果接口未协商 HTTP/2（%q）", protocol)
			}
			transport.logged.Do(func() {
				if transport.record != nil {
					transport.record(diagnosticEvent{
						Level:   "info",
						Event:   "hongguo_tls_fingerprint",
						Host:    host,
						Message: "红果接口已切换 Cronet ClientHello 指纹（HTTP/2）",
					})
				}
			})
			return connection, nil
		}
		transport.client = &http.Client{
			Transport: &http2.Transport{
				DialTLSContext:   dialTLS,
				IdleConnTimeout:  90 * time.Second,
				ReadIdleTimeout:  30 * time.Second,
				PingTimeout:      10 * time.Second,
				AllowHTTP:        false,
				WriteByteTimeout: 15 * time.Second,
			},
			// 超时由上层 context 控制，这里只兜底。
			Timeout: 45 * time.Second,
		}
	})
	return transport.client
}

func (transport *hongguoRouteTransport) CloseIdleConnections() {
	if transport.client != nil {
		transport.client.CloseIdleConnections()
	}
	if closer, ok := transport.base.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}
