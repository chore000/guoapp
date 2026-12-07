package core

import (
	"context"
	"os"
	"testing"
	"time"
)

// TestProbeSigner 自检签名服务：/ready 是否就绪、能否为一个真实取流请求签出六个头。
// HG_SIGNER=1 go test -run TestProbeSigner -v -count=1
func TestProbeSigner(t *testing.T) {
	if os.Getenv("HG_SIGNER") != "1" {
		t.Skip("set HG_SIGNER=1 to probe the signer service")
	}
	base, token := hongguoSignerConfig()
	if base == "" {
		t.Fatal("未配置 ZGJ_HONGGUO_SIGNER_URL")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ready, err := hongguoSignerReady(ctx)
	if err != nil {
		t.Fatalf("签名服务不可用 %s: %v", base, err)
	}
	t.Logf("签名服务 %s ready=%v token=%v", base, ready, token != "")
	if !ready {
		t.Fatal("签名服务尚未就绪，等 10-20 秒再试")
	}
	payload, err := hongguoVideoModelBatchPayload([]string{"7700158026468035646"})
	if err != nil {
		t.Fatalf("构造请求体失败: %v", err)
	}
	deviceID, installID := "3731082099830167", "2451291466930698"
	address, _ := hgv3SignAppPost(hongguoAppBaseURL+"/novel/player/multi_video_model/v1/", payload, deviceID, installID)
	started := time.Now()
	headers, err := hongguoSignedHeadersViaSigner(ctx, address, payload)
	if err != nil {
		t.Fatalf("签名失败: %v", err)
	}
	t.Logf("签名耗时 %s，返回 %d 个头", time.Since(started).Round(time.Millisecond), len(headers))
	for _, key := range []string{"X-Gorgon", "X-Helios", "X-Medusa", "X-Khronos", "X-Argus", "X-Ladon"} {
		value := headers[key]
		if value == "" {
			t.Errorf("缺少签名头 %s", key)
			continue
		}
		if len(value) > 24 {
			value = value[:24] + "…"
		}
		t.Logf("  %-10s %s", key, value)
	}
}
