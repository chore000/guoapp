package core

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/aes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

// zzHuangdouCall 复制 callOnce，但 deviceType 可参数化，用于探测站源付费策略是否随端型变化。
func zzHuangdouCall(c *huangdouAPIClient, ctx context.Context, path string, data map[string]any, deviceType string, out *any) error {
	rid := uuidLike()
	key, err := huangdouKey(rid)
	if err != nil {
		return err
	}
	iv := make([]byte, aes.BlockSize)
	if _, err := rand.Read(iv); err != nil {
		return err
	}
	plain, err := json.Marshal(map[string]any{"token": "", "deviceId": c.deviceID, "data": data})
	if err != nil {
		return err
	}
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	if _, err := zw.Write(plain); err != nil {
		return err
	}
	if err := zw.Close(); err != nil {
		return err
	}
	cipherText, err := aesCBCEncrypt(gz.Bytes(), key, iv)
	if err != nil {
		return err
	}
	body := append(append([]byte{}, iv...), cipherText...)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.host, "/")+"/api"+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120 Safari/537.36")
	req.Header.Set("Accept", "*/*")
	req.Header.Set("Origin", c.host)
	req.Header.Set("Referer", c.host+"/home")
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("version", huangdouVersion)
	req.Header.Set("deviceType", deviceType)
	req.Header.Set("requestId", rid)
	req.Header.Set("sessionId", c.sessionID)
	resp, err := c.d.doPreparedCatalogRequest(req, 20*time.Second, func(prepared *http.Request) {
		timestamp := strconv.FormatInt(time.Now().Unix(), 10)
		signRaw := "Dart|" + c.sessionID + "|" + rid + "|" + timestamp + "|" + path
		signSum := sha256.Sum256([]byte(signRaw))
		prepared.Header.Set("time", timestamp)
		prepared.Header.Set("sign", hex.EncodeToString(signSum[:])+"-"+timestamp)
	})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	blob, err := io.ReadAll(io.LimitReader(resp.Body, providerMaxBodyBytes+1))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &huangdouAPIError{code: "http", message: "HTTP " + strconv.Itoa(resp.StatusCode)}
	}
	decoded, err := huangdouDecode(blob, key)
	if err != nil {
		return err
	}
	if envelope, ok := decoded.(map[string]any); ok {
		if status := mapString(envelope, "status"); status != "" && status != "y" {
			return &huangdouAPIError{code: mapString(envelope, "errorCode", "error_code", "code"), message: "拒绝: " + firstNonEmpty(mapString(envelope, "msg", "message", "error"), status)}
		}
	}
	if out != nil {
		*out = decoded
	}
	return nil
}

// 探测不同 deviceType 下第 2 集是否仍只给试看。
func TestZZHuangdouDeviceTypes(t *testing.T) {
	engine, err := newNativeEngine(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(engine.downloads.close)
	d := engine.downloader
	client := newHuangdouAPIClient(d)

	const id = "ef78e53fd1ba5b1d"
	for _, deviceType := range []string{"web", "android", "ios", "h5", "pc", "mweb", "wechat", "app"} {
		for _, seq := range []int{1, 2, 5} {
			var out any
			err := zzHuangdouCall(client, context.Background(), "/drama/play",
				map[string]any{"id": id, "seq": strconv.Itoa(seq)}, deviceType, &out)
			raw, _ := json.Marshal(out)
			preview := ""
			data := huangdouDataMap(out)
			preview = mapString(data, "m3u8")
			isPreview := mapString(data, "is_preview")
			t.Logf("deviceType=%-7s seq=%d err=%v is_preview=%q m3u8=%s", deviceType, seq, err, isPreview, truncate(preview, 120))
			if err != nil {
				t.Logf("   raw=%s", truncate(string(raw), 300))
			}
		}
	}
}
