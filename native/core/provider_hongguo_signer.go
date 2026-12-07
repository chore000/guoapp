package core

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

// openhongguo-signer 兜底：进程外签名服务，在 unidbg 里跑 App 自带的 libmetasec_ml.so。
//
// 为什么需要它：内置签名是按抓包移植的，服务端一换档位就得等我们改代码发版；
// 签名服务跑的是 App 自己的 .so，换档时更新镜像即可恢复，不用动客户端。
//
// 启用方式（默认关闭，不配环境变量就完全走内置签名）：
//
//	ZGJ_HONGGUO_SIGNER_URL=http://127.0.0.1:19830
//	ZGJ_HONGGUO_SIGNER_TOKEN=<可选，服务端设了 SIGNER_TOKEN 时必填>
//	ZGJ_HONGGUO_SIGNER_ALWAYS=1   # 可选：不先用内置签名，直接全部交给签名服务
//
// 取值与协议见 https://github.com/beilunyang/openhongguo 的 signer/README.md：
// POST /feature-hash  {"url": ..., "body_hex": ...} -> {"headers": {...}}。
const (
	hongguoSignerFeatureHashPath = "/feature-hash"
	hongguoSignerReadyPath       = "/ready"
	hongguoSignerTimeout         = 15 * time.Second
)

// hongguoSignerConfig 返回签名服务地址与 token，未配置时地址为空。
func hongguoSignerConfig() (string, string) {
	base := strings.TrimRight(strings.TrimSpace(os.Getenv("ZGJ_HONGGUO_SIGNER_URL")), "/")
	token := strings.TrimSpace(os.Getenv("ZGJ_HONGGUO_SIGNER_TOKEN"))
	return base, token
}

// hongguoSignerAlways 表示跳过内置签名，所有请求都交给签名服务。
func hongguoSignerAlways() bool {
	return strings.TrimSpace(os.Getenv("ZGJ_HONGGUO_SIGNER_ALWAYS")) == "1"
}

// hongguoSignerEnabled 表示已配置签名服务。取流侧据此避免「外签 + 同域补发」叠加成 4 个请求。
func hongguoSignerEnabled() bool {
	base, _ := hongguoSignerConfig()
	return base != ""
}

// hongguoSignedHeadersViaSigner 让签名服务为这条请求生成签名头。
// 返回的头需要原样覆盖到请求上：X-Gorgon / X-Helios / X-Medusa / X-Khronos / X-Argus / X-Ladon。
func hongguoSignedHeadersViaSigner(ctx context.Context, address string, body []byte) (map[string]string, error) {
	base, token := hongguoSignerConfig()
	if base == "" {
		return nil, errors.New("未配置红果签名服务")
	}
	payload, err := json.Marshal(map[string]string{
		"url":      address,
		"body_hex": hex.EncodeToString(body),
	})
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, base+hongguoSignerFeatureHashPath, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	if token != "" {
		// SDK 侧 Transport 拒绝 Authorization 头，签名服务同时接受这两种写法。
		request.Header.Set("X-Signer-Token", token)
	}
	client := &http.Client{Timeout: hongguoSignerTimeout}
	response, err := client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("红果签名服务不可用：%w", err)
	}
	defer response.Body.Close()
	content, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		var failure struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(content, &failure)
		reason := strings.TrimSpace(failure.Error)
		if reason == "" {
			reason = fmt.Sprintf("HTTP %d", response.StatusCode)
		}
		return nil, fmt.Errorf("红果签名服务拒绝签名：%s", truncate(reason, 160))
	}
	var result struct {
		Headers map[string]string `json:"headers"`
	}
	if err := json.Unmarshal(content, &result); err != nil {
		return nil, errors.New("红果签名服务返回格式异常")
	}
	if len(result.Headers) == 0 {
		return nil, errors.New("红果签名服务未返回签名头")
	}
	return result.Headers, nil
}

// hongguoSignerOwnedHeaders 是签名服务负责的签名头：用它的结果整体替换本地值，
// 其余头（Content-Type / Content-Encoding / x-ss-stub 等）保留本地计算的结果。
var hongguoSignerOwnedHeaders = map[string]bool{
	"x-gorgon":  true,
	"x-helios":  true,
	"x-medusa":  true,
	"x-khronos": true,
	"x-argus":   true,
	"x-ladon":   true,
}

func mergeHongguoSignerHeaders(local, signed map[string]string) map[string]string {
	merged := make(map[string]string, len(local)+len(signed))
	for key, value := range local {
		if hongguoSignerOwnedHeaders[strings.ToLower(key)] {
			continue
		}
		merged[key] = value
	}
	for key, value := range signed {
		merged[key] = value
	}
	return merged
}

// hongguoSignerReady 供启动自检与探针使用。
func hongguoSignerReady(ctx context.Context) (bool, error) {
	base, _ := hongguoSignerConfig()
	if base == "" {
		return false, errors.New("未配置红果签名服务")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, base+hongguoSignerReadyPath, nil)
	if err != nil {
		return false, err
	}
	client := &http.Client{Timeout: 5 * time.Second}
	response, err := client.Do(request)
	if err != nil {
		return false, err
	}
	defer response.Body.Close()
	var state struct {
		Ready bool `json:"ready"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 1<<16)).Decode(&state); err != nil {
		return false, err
	}
	return state.Ready, nil
}
