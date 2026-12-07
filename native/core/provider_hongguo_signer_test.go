package core

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestHongguoSignProfileSwitch 守住签名档位的可切换性：
// 服务端换档时只需要改环境变量，不应该再改代码。
func TestHongguoSignProfileSwitch(t *testing.T) {
	legacy := hongguoSignProfileFor("")
	if legacy.Name != "v04.06.04" || legacy.SDKCode != 67503104 {
		t.Fatalf("默认档应为 v04.06.04 / 0x04060400，实际 %s / %#x", legacy.Name, legacy.SDKCode)
	}
	if legacy.Flags != [2]byte{0x40, 0x01} {
		t.Fatalf("默认档 gorgon 标志应为 40 01，实际 %x", legacy.Flags)
	}
	fresh := hongguoSignProfileFor("v04.10.03")
	if fresh.SDKCode != 67764992 {
		t.Fatalf("v04.10.03 档 SDKCode 应为 0x040a0300，实际 %#x", fresh.SDKCode)
	}
	if fresh.Flags != [2]byte{0x04, 0x05} {
		t.Fatalf("v04.10.03 档标志应为 04 05，实际 %x", fresh.Flags)
	}
	if fresh.Model != "xiaomi_8662_64" {
		t.Fatalf("v04.10.03 档机型应为 xiaomi_8662_64，实际 %s", fresh.Model)
	}
	if fallback := hongguoSignProfileFor("不存在"); fallback.Name != legacy.Name {
		t.Fatalf("未知档位应回退默认档，实际 %s", fallback.Name)
	}
}

// TestHongguoBatchPayloadGroupsByContentType 守住合集分集的分桶：
// 合集分集（1003）混进短剧桶（1004）会被服务端判成空包。
func TestHongguoBatchPayloadGroupsByContentType(t *testing.T) {
	raw, err := hongguoVideoModelBatchPayloadGrouped(
		[]string{"7700000000000010001", "7700000000000010002", "7700000000000010001"},
		map[string]string{"7700000000000010002": "1003"},
	)
	if err != nil {
		t.Fatalf("构造请求体失败: %v", err)
	}
	var body struct {
		Mixed map[string][]string `json:"mixed_video_id_map"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("请求体不是合法 JSON: %v", err)
	}
	if got := len(body.Mixed["1004"]); got != 1 {
		t.Fatalf("1004 桶应只有 1 个 ID（去重后），实际 %d: %v", got, body.Mixed)
	}
	if got := len(body.Mixed["1003"]); got != 1 {
		t.Fatalf("1003 桶应有 1 个合集分集，实际 %d: %v", got, body.Mixed)
	}
	// 没有类型信息时保持旧行为：全部落在 1004 桶。
	plain, err := hongguoVideoModelBatchPayload([]string{"7700000000000010001"})
	if err != nil {
		t.Fatalf("构造请求体失败: %v", err)
	}
	var simple struct {
		Mixed map[string][]string `json:"mixed_video_id_map"`
	}
	if err := json.Unmarshal(plain, &simple); err != nil {
		t.Fatalf("请求体不是合法 JSON: %v", err)
	}
	if len(simple.Mixed) != 1 || len(simple.Mixed["1004"]) != 1 {
		t.Fatalf("无类型信息时应只出现 1004 桶，实际 %v", simple.Mixed)
	}
}

// TestHongguoSignerHeaders 验证签名服务协议：请求体是 url + body_hex，
// 返回的头只覆盖签名头，其余本地头保留。
func TestHongguoSignerHeaders(t *testing.T) {
	var gotURL, gotBody string
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != hongguoSignerFeatureHashPath {
			t.Errorf("签名服务路径不对: %s", request.URL.Path)
		}
		if request.Header.Get("X-Signer-Token") != "secret" {
			t.Errorf("缺少签名服务 token")
		}
		var payload struct {
			URL     string `json:"url"`
			BodyHex string `json:"body_hex"`
		}
		_ = json.NewDecoder(request.Body).Decode(&payload)
		gotURL, gotBody = payload.URL, payload.BodyHex
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"headers":{"X-Gorgon":"aa","X-Helios":"bb","X-Medusa":"cc","X-Khronos":"1700000000","X-Argus":"dd","X-Ladon":"ee"}}`))
	}))
	defer server.Close()
	t.Setenv("ZGJ_HONGGUO_SIGNER_URL", server.URL+"/")
	t.Setenv("ZGJ_HONGGUO_SIGNER_TOKEN", "secret")

	body := []byte(`{"video_id":"1"}`)
	headers, err := hongguoSignedHeadersViaSigner(context.Background(), "https://api.example.com/x?device_id=1", body)
	if err != nil {
		t.Fatalf("调用签名服务失败: %v", err)
	}
	if gotURL != "https://api.example.com/x?device_id=1" {
		t.Fatalf("签名服务收到的 URL 不对: %s", gotURL)
	}
	if gotBody != hex.EncodeToString(body) {
		t.Fatalf("签名服务收到的 body_hex 不对: %s", gotBody)
	}
	if headers["X-Gorgon"] != "aa" || headers["X-Medusa"] != "cc" {
		t.Fatalf("签名头解析结果不对: %v", headers)
	}
	merged := mergeHongguoSignerHeaders(map[string]string{
		"x-gorgon":         "local",
		"Content-Type":     "application/json",
		"x-ss-stub":        "STUB",
		"Content-Encoding": "gzip",
	}, headers)
	if merged["x-gorgon"] == "local" || merged["X-Gorgon"] != "aa" {
		t.Fatalf("签名头应被服务端结果覆盖: %v", merged)
	}
	if merged["Content-Type"] != "application/json" || merged["x-ss-stub"] != "STUB" || merged["Content-Encoding"] != "gzip" {
		t.Fatalf("非签名头应保留本地值: %v", merged)
	}
	for key := range merged {
		if strings.EqualFold(key, "x-gorgon") && key != "x-gorgon" && key != "X-Gorgon" {
			t.Fatalf("合并后出现重复签名头: %v", merged)
		}
	}
}

// TestHongguoSignerRejected 验证签名服务报错时能把原因带出来，而不是被吞成空包。
func TestHongguoSignerRejected(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = writer.Write([]byte(`{"error":"openhongguo-signer: signer refused the request"}`))
	}))
	defer server.Close()
	t.Setenv("ZGJ_HONGGUO_SIGNER_URL", server.URL)
	t.Setenv("ZGJ_HONGGUO_SIGNER_TOKEN", "")
	if _, err := hongguoSignedHeadersViaSigner(context.Background(), "https://api.example.com/x", nil); err == nil {
		t.Fatal("签名服务拒绝时应返回错误")
	} else if !strings.Contains(err.Error(), "拒绝签名") {
		t.Fatalf("错误信息应说明被拒绝，实际: %v", err)
	}
}
