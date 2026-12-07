package core

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// 取流网关只对在服务端注册过的设备身份下发播放信息：本地随机拼出的 device_id
// 一律得到 HTTP 200 + 空 body。这里复刻客户端的匿名注册包（ss_app_log），
// 拿到服务端分配的 device_id_str / install_id_str 后落盘复用；
// 空响应时丢弃档案重新注册一套新身份。

const (
	hongguoRegisterPath        = "/service/2/device_register/"
	hongguoAnonymousDeviceFile = "hongguo-anonymous-device.json"
	hongguoRegisterVersion     = "7.3.9.32"
	hongguoRegisterVersionCode = 73932
)

// 注册域名按实测顺序排列，首个失败时换下一个。
var hongguoRegisterHosts = []string{
	"https://log5-applog-lq.fqnovel.com",
	"https://log5-applog-lf.fqnovel.com",
}

// tt-data 信封常量，用于封装注册包（算法常量，非设备密钥）。
var (
	hongguoTTConstant, _ = hex.DecodeString("4dd4c2e6b83162090e52b3c7a6733ba41cb2462b829ab58a196b39db57177524f49baf7f08e8d68d26a72e37c1a95a2f1f05a51892aef2949732b62a38aadd58")
	hongguoTTPrefix, _   = hex.DecodeString("3176c9b6d71579d7e82179c9e7cbde787b54d541bad3b15f2e8fed92293fa25a")
)

type hongguoAnonymousDevice struct {
	DeviceID  string    `json:"deviceId"`
	InstallID string    `json:"installId"`
	CDID      string    `json:"cdid,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
}

// hongguoTTPack 按客户端的 ss_app_log 封装格式输出：
// 6 字节信封头 + 32 字节前缀 + AES-128-CBC(SHA-512(明文) || 明文)。
func hongguoTTPack(input []byte) []byte {
	prefixHash := sha512.Sum512(hongguoTTPrefix)
	material := sha512.Sum512(append(prefixHash[:], hongguoTTConstant...))
	digest := sha512.Sum512(input)
	plain := make([]byte, 0, len(digest)+len(input)+aes.BlockSize)
	plain = append(plain, digest[:]...)
	plain = append(plain, input...)
	if padding := aes.BlockSize - len(plain)%aes.BlockSize; padding > 0 {
		for index := 0; index < padding; index++ {
			plain = append(plain, byte(padding))
		}
	}
	block, err := aes.NewCipher(material[:16])
	if err != nil {
		return nil
	}
	encrypted := make([]byte, len(plain))
	cipher.NewCBCEncrypter(block, material[16:32]).CryptBlocks(encrypted, plain)
	out := make([]byte, 0, 6+len(hongguoTTPrefix)+len(encrypted))
	out = append(out, 0x74, 0x63, 0x05, 0x10, 0x00, 0x00)
	out = append(out, hongguoTTPrefix...)
	return append(out, encrypted...)
}

func hongguoRandomHex(length int) string {
	buffer := make([]byte, length)
	if _, err := rand.Read(buffer); err != nil {
		return strings.Repeat("0", length*2)
	}
	return hex.EncodeToString(buffer)
}

func hongguoRandomUUID() string {
	buffer := make([]byte, 16)
	if _, err := rand.Read(buffer); err != nil {
		return ""
	}
	buffer[6] = (buffer[6] & 0x0f) | 0x40
	buffer[8] = (buffer[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", buffer[0:4], buffer[4:6], buffer[6:8], buffer[8:10], buffer[10:16])
}

// hongguoRegisterPayload 构造注册用的 ss_app_log 明文（未压缩）。
func hongguoRegisterPayload(now time.Time, cdid, reqID string) []byte {
	oaid := hongguoRandomHex(16)
	header := map[string]any{
		"display_name":          "红果免费短剧",
		"update_version_code":   hongguoRegisterVersionCode,
		"manifest_version_code": hongguoRegisterVersionCode,
		"app_version_minor":     hongguoRegisterVersion,
		"aid":                   8662,
		"channel":               "update_64",
		"package":               "com.phoenix.read",
		"app_version":           hongguoRegisterVersion,
		"version_code":          hongguoRegisterVersionCode,
		"os":                    "Android",
		"os_version":            "16",
		"os_api":                36,
		"device_model":          "25053RT47C",
		"device_brand":          "Redmi",
		"device_manufacturer":   "Xiaomi",
		"cpu_abi":               "arm64-v8a",
		"language":              "zh",
		"timezone":              8,
		"access":                "wifi",
		"region":                "CN",
		"tz_name":               "Asia/Shanghai",
		"tz_offset":             28800,
		"cdid":                  cdid,
		"openudid":              hongguoRandomHex(20),
		"clientudid":            hongguoRandomUUID(),
		"ipv6_list":             []any{},
		"sim_serial_number":     []any{},
		"oaid": map[string]any{
			"req_id":              reqID,
			"hw_id_version_code":  "0",
			"take_ms":             "6",
			"is_track_limited":    "false",
			"query_times":         "1",
			"id":                  oaid,
			"time":                strconv.FormatInt(now.Add(-200*time.Millisecond).UnixMilli(), 10),
		},
		"oaid_may_support": true,
		"req_id":           reqID,
		"device_platform":  "android",
		"guest_mode":       0,
		"is_system_app":    0,
		"sdk_flavor":       "china",
		"device_id":        "0",
		"install_id":       "0",
	}
	encoded, err := json.Marshal(header)
	if err != nil {
		return nil
	}
	payload := bytes.NewBufferString(`{"magic_tag":"ss_app_log","header":`)
	payload.Write(encoded)
	payload.WriteString(`,"_gen_time":`)
	payload.WriteString(strconv.FormatInt(now.UnixMilli(), 10))
	payload.WriteString("}")
	return payload.Bytes()
}

// hongguoRegisterBody 把明文字段按 ss_app_log 顺序拼装、gzip 压缩后再套 tt-data 信封。
func hongguoRegisterBody(now time.Time, cdid, reqID string) []byte {
	plain := hongguoRegisterPayload(now, cdid, reqID)
	if len(plain) == 0 {
		return nil
	}
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	if _, err := writer.Write(plain); err != nil {
		return nil
	}
	if err := writer.Close(); err != nil {
		return nil
	}
	return hongguoTTPack(compressed.Bytes())
}

// parseHongguoRegisterResponse 读取服务端分配的设备号；缺号即视为注册失败。
func parseHongguoRegisterResponse(raw []byte) (string, string, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var fields map[string]any
	if err := decoder.Decode(&fields); err != nil {
		return "", "", errors.New("红果设备注册响应无法解析")
	}
	deviceID := firstNonEmpty(mapString(fields, "device_id_str"), jsonNumberText(fields["device_id"]))
	installID := firstNonEmpty(mapString(fields, "install_id_str"), jsonNumberText(fields["install_id"]))
	if !hongguoNumericID.MatchString(deviceID) || !hongguoNumericID.MatchString(installID) {
		return "", "", errors.New("红果设备注册未返回有效设备号")
	}
	if strings.Trim(deviceID, "0") == "" || strings.Trim(installID, "0") == "" {
		return "", "", errors.New("红果设备注册未返回有效设备号")
	}
	return deviceID, installID, nil
}

func jsonNumberText(value any) string {
	switch value := value.(type) {
	case json.Number:
		return value.String()
	case string:
		return strings.TrimSpace(value)
	default:
		return ""
	}
}

func (downloader *Downloader) hongguoAnonymousDevicePath() string {
	if downloader.cfg.dataDir == "" {
		return ""
	}
	return filepath.Join(downloader.cfg.dataDir, hongguoAnonymousDeviceFile)
}

// loadHongguoAnonymousDevice 读取已注册的设备档案。
func (downloader *Downloader) loadHongguoAnonymousDevice() (hongguoAnonymousDevice, bool) {
	path := downloader.hongguoAnonymousDevicePath()
	if path == "" {
		return hongguoAnonymousDevice{}, false
	}
	content, err := os.ReadFile(path)
	if err != nil || len(content) == 0 {
		return hongguoAnonymousDevice{}, false
	}
	var entry hongguoAnonymousDevice
	if json.Unmarshal(content, &entry) != nil {
		return hongguoAnonymousDevice{}, false
	}
	if !hongguoNumericID.MatchString(entry.DeviceID) || !hongguoNumericID.MatchString(entry.InstallID) {
		return hongguoAnonymousDevice{}, false
	}
	return entry, true
}

func (downloader *Downloader) storeHongguoAnonymousDevice(entry hongguoAnonymousDevice) {
	path := downloader.hongguoAnonymousDevicePath()
	if path == "" {
		return
	}
	if entry.CreatedAt.IsZero() {
		entry.CreatedAt = time.Now()
	}
	encoded, err := json.Marshal(entry)
	if err != nil {
		return
	}
	_ = os.WriteFile(path, encoded, 0o600)
}

func (downloader *Downloader) dropHongguoAnonymousDevice() {
	if path := downloader.hongguoAnonymousDevicePath(); path != "" {
		_ = os.Remove(path)
	}
}

// registerHongguoDevice 向注册接口申请一套匿名设备身份。
func (downloader *Downloader) registerHongguoDevice(ctx context.Context) (hongguoAnonymousDevice, error) {
	now := time.Now()
	cdid := hongguoRandomUUID()
	body := hongguoRegisterBody(now, cdid, hongguoRandomUUID())
	if len(body) == 0 {
		return hongguoAnonymousDevice{}, errors.New("红果设备注册包构造失败")
	}
	query := url.Values{
		"device_platform": {"android"},
		"aid":             {"8662"},
		"app_name":        {"novelread"},
		"version_code":    {strconv.Itoa(hongguoRegisterVersionCode)},
		"tt_data":         {"a"},
		"device_id":       {"0"},
		"iid":             {"0"},
	}
	stub := strings.ToUpper(fmt.Sprintf("%x", md5.Sum(body)))
	var lastErr error
	for _, host := range hongguoRegisterHosts {
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, host+hongguoRegisterPath+"?"+query.Encode(), bytes.NewReader(body))
		if err != nil {
			lastErr = err
			continue
		}
		request.Header.Set("Content-Type", "application/octet-stream")
		request.Header.Set("X-SS-STUB", stub)
		request.Header.Set("User-Agent", hgv3UserAgent)
		hongguoSession.apply(request)
		response, err := downloader.doMediaRequest(request)
		if err != nil {
			lastErr = err
			continue
		}
		hongguoSession.absorb(response)
		raw, readErr := io.ReadAll(io.LimitReader(response.Body, 8<<10))
		response.Body.Close()
		if readErr != nil {
			lastErr = readErr
			continue
		}
		if response.StatusCode != http.StatusOK {
			lastErr = fmt.Errorf("红果设备注册 HTTP %d", response.StatusCode)
			continue
		}
		deviceID, installID, parseErr := parseHongguoRegisterResponse(raw)
		if parseErr != nil {
			lastErr = parseErr
			continue
		}
		entry := hongguoAnonymousDevice{DeviceID: deviceID, InstallID: installID, CDID: cdid, CreatedAt: now}
		downloader.storeHongguoAnonymousDevice(entry)
		return entry, nil
	}
	if lastErr == nil {
		lastErr = errors.New("红果设备注册失败")
	}
	return hongguoAnonymousDevice{}, lastErr
}
