package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"testing"
	"time"
)

// TestProbeHongguoIdentitySwitch 验证「换设备身份能否看到取流数据」：
// 真机导入身份 / 应用当前匿名身份 / 若干全新注册身份，逐个打取流接口，
// 同时用详情接口做对照，确认身份本身是有效的。
//
//	HG_PROBE_HGIDENT=1 go test ./core/ -run TestProbeHongguoIdentitySwitch -v
func TestProbeHongguoIdentitySwitch(t *testing.T) {
	if os.Getenv("HG_PROBE_HGIDENT") != "1" {
		t.Skip("set HG_PROBE_HGIDENT=1")
	}
	videoID := os.Getenv("HG_PROBE_VID")
	if videoID == "" {
		videoID = "7703410922106145816"
	}
	downloader := &Downloader{cfg: Config{dataDir: t.TempDir(), Retries: 1, PageSize: 30},
		client: &http.Client{Timeout: 25 * time.Second}, limiter: newRequestLimiter(3, 0), providerHosts: map[string]string{}}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Second)
	defer cancel()

	type identity struct{ name, device, install string }
	identities := []identity{
		{"真机导入身份", "3731082099830167", "709657626161795"},
		{"应用当前匿名", "692070751164096", "692070751168192"},
	}
	// 再注册三个全新身份，覆盖「换新设备是否能绕过」。
	for round := 1; round <= 3; round++ {
		downloader.resetHongguoMediaDevice()
		device, install, err := downloader.hongguoMediaIdentity(ctx)
		if err != nil {
			t.Logf("注册全新身份 #%d 失败: %v", round, err)
			continue
		}
		identities = append(identities, identity{fmt.Sprintf("全新注册#%d", round), device, install})
		time.Sleep(400 * time.Millisecond)
	}

	profile := hgProbeProfile{name: "ident", version: "74132", ua: hgProbeUA74132, gzipBody: true}
	body, err := hongguoVideoModelBatchPayload([]string{videoID})
	if err != nil {
		t.Fatal(err)
	}
	detailBody, err := json.Marshal(map[string]any{
		"video_id": videoID, "content_type": 1,
		"biz_param": map[string]any{"need_all_video_definition": true, "video_platform": 0},
	})
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Timeout: 25 * time.Second}

	send := func(address string, headers map[string]string, payload []byte) (int, int, string) {
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, address, bytes.NewReader(payload))
		if err != nil {
			return 0, 0, err.Error()
		}
		for key, value := range headers {
			request.Header.Set(key, value)
		}
		response, err := client.Do(request)
		if err != nil {
			return 0, 0, err.Error()
		}
		raw, _ := io.ReadAll(io.LimitReader(response.Body, 2<<20))
		response.Body.Close()
		return response.StatusCode, len(raw), ""
	}

	for _, item := range identities {
		// 对照：详情接口（同一身份、同一套签名）
		detailAddress, detailHeaders, detailPayload := hgProbeBuild(hongguoAppBaseURL+"/novel/player/video_detail/v1/",
			detailBody, item.device, item.install, profile)
		detailStatus, detailBytes, detailErr := send(detailAddress, detailHeaders, detailPayload)

		address, headers, payload := hgProbeBuild(hongguoAppBaseURL+"/novel/player/multi_video_model/preload/v1",
			body, item.device, item.install, profile)
		mediaStatus, mediaBytes, mediaErr := send(address, headers, payload)

		detailNote := fmt.Sprintf("HTTP %d %dB", detailStatus, detailBytes)
		if detailErr != "" {
			detailNote = "错误 " + truncate(detailErr, 30)
		}
		mediaNote := fmt.Sprintf("HTTP %d %dB", mediaStatus, mediaBytes)
		if mediaErr != "" {
			mediaNote = "错误 " + truncate(mediaErr, 30)
		}
		verdict := "无数据"
		if mediaBytes > 0 {
			verdict = "有数据"
		}
		t.Logf("%-14s device=%-18s 详情=%-16s 取流=%-14s %s",
			item.name, item.device, detailNote, mediaNote, verdict)
		time.Sleep(1500 * time.Millisecond)
	}
}
