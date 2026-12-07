package core

import (
	"crypto/md5"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
)

// TestProbeHongguoSignCompare 用真机抓包里同一份输入（URL 查询串、请求体、khronos），
// 复算我们生成的签名头，与真机实际值逐字节对比，定位哪一项实现有偏差。
//
//	HG_PROBE_SIGCMP=1 HG_REQ_FILE=D:\dev\_hg_req.json go test ./core/ -run TestProbeHongguoSignCompare -v
func TestProbeHongguoSignCompare(t *testing.T) {
	if os.Getenv("HG_PROBE_SIGCMP") != "1" {
		t.Skip("set HG_PROBE_SIGCMP=1")
	}
	file := os.Getenv("HG_REQ_FILE")
	if file == "" {
		file = `D:\dev\_hg_req.json`
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("读取请求失败: %v", err)
	}
	var captured struct {
		URL     string            `json:"url"`
		Headers map[string]string `json:"headers"`
		BodyB64 string            `json:"body_b64"`
	}
	if err := json.Unmarshal(raw, &captured); err != nil {
		t.Fatal(err)
	}
	body, err := base64.StdEncoding.DecodeString(captured.BodyB64)
	if err != nil {
		t.Fatal(err)
	}
	headers := map[string]string{}
	for key, value := range captured.Headers {
		headers[strings.ToLower(key)] = value
	}
	query := ""
	if index := strings.Index(captured.URL, "?"); index >= 0 {
		query = captured.URL[index+1:]
	}
	khronos, err := strconv.ParseInt(headers["x-khronos"], 10, 64)
	if err != nil {
		t.Fatalf("x-khronos 异常: %v", err)
	}
	deviceID := "3731082099830167"
	if index := strings.Index(query, "device_id="); index >= 0 {
		rest := query[index+len("device_id="):]
		if cut := strings.IndexAny(rest, "&"); cut >= 0 {
			deviceID = rest[:cut]
		} else {
			deviceID = rest
		}
	}
	t.Logf("khronos=%d device_id=%s body=%dB query=%dB", khronos, deviceID, len(body), len(query))

	compare := func(name, ours, theirs string) {
		status := "一致"
		if ours != theirs {
			status = "不一致"
		}
		t.Logf("%-10s %s", name, status)
		t.Logf("    真机: %s", truncate(theirs, 120))
		t.Logf("    我们: %s", truncate(ours, 120))
	}

	compare("x-argus", base64.StdEncoding.EncodeToString(hgv3LE32(uint32(khronos))), headers["x-argus"])
	compare("x-ladon", base64.StdEncoding.EncodeToString(hgv3BE32(uint32(khronos))), headers["x-ladon"])
	compare("x-medusa",
		hgv3BuildMedusa(captured.URL, body, uint32(khronos), deviceID, hgv3VersionCode),
		headers["x-medusa"])

	// gorgon / helios 内部带随机量，只能比长度与前缀结构。
	ourGorgon := hgv3XGorgon([]byte(query), body, uint32(khronos), 0)
	t.Logf("x-gorgon   真机长度=%d 我们长度=%d 前缀(真/我)=%s/%s",
		len(headers["x-gorgon"]), len(ourGorgon), truncate(headers["x-gorgon"], 8), truncate(ourGorgon, 8))
	ourHelios := hgv3Helios(uint32(khronos), 0)
	t.Logf("x-helios   真机长度=%d 我们长度=%d", len(headers["x-helios"]), len(ourHelios))
	t.Logf("x-ss-stub  真机=%s 我们(md5)=%s", headers["x-ss-stub"], strings.ToUpper(fmt.Sprintf("%x", md5.Sum(body))))
}
