package core

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 红桃视频（com.hearts.htsp.video，安装于虚拟化容器 etrs.axo1edy4yjblo.wuwngu1z）。
//
// 协议要点：
//   - 业务域由 /ht/lchac 下发（tmc 字段），主域 api.wyynxr.cn 仅作兜底。
//   - 请求体整体 AES-128-CBC 加密：key = 毫秒时间戳后 6 位 + "o639etrs.a"，iv = "wngu1zt^ss3b4f1f"。
//   - 响应体的 data 字段同样是密文，解密后为「JSON + 零填充 + PKCS#7」。
//   - 请求头 bundleId 必须等于实际安装包名，否则服务端返回「参数错误」；sign 不参与校验。

const (
	hongtaoBundleID     = "etrs.axo1edy4yjblo.wuwngu1z"
	hongtaoDeviceID     = "3b4f1fa81b6b03a6"
	hongtaoKeySuffix    = "o639etrs.a"
	hongtaoIV           = "wngu1zt^ss3b4f1f"
	hongtaoAppVersion   = "1.0.10"
	hongtaoRequestLimit = 15 * time.Second
	hongtaoHostFile     = "hongtao-hosts.json"
	hongtaoHostTTL      = 12 * time.Hour
	hongtaoCategoryTTL  = 6 * time.Hour
	hongtaoShowID       = 11
)

// 主域与历史备用域：/ht/lchac 下发的 tmc 域名池之外再兜底几组，保证主域被封仍有线路。
var (
	hongtaoPrimaryHost  = "https://api.wyynxr.cn"
	hongtaoFallbackHosts = []string{
		"https://api.imeqfv.com",
		"https://api.jxdfm2.com",
		"https://api.rzwccz.com",
		"https://api.xxlfuh.com",
		"https://api.ywcvq.com",
		"https://api.zswptt.com",
	}
)

type hongtaoHostState struct {
	Hosts     []string  `json:"hosts"`
	UpdatedAt time.Time `json:"updatedAt"`
}

var hongtaoCategoryCache struct {
	sync.Mutex
	entries   []nativeCategory
	expiresAt time.Time
}

// ---------------------------------------------------------------- 加密层

// hongtaoKey 派生 16 字节密钥：毫秒时间戳后 6 位拼接固定后缀。
func hongtaoKey(stamp int64) []byte {
	digits := strconv.FormatInt(stamp, 10)
	if len(digits) > 6 {
		digits = digits[len(digits)-6:]
	}
	for len(digits) < 6 {
		digits = "0" + digits
	}
	key := make([]byte, 0, aes.BlockSize)
	key = append(key, digits...)
	key = append(key, hongtaoKeySuffix...)
	return key
}

func hongtaoPad(raw []byte, size int) []byte {
	pad := size - len(raw)%size
	return append(raw, bytes.Repeat([]byte{byte(pad)}, pad)...)
}

// hongtaoUnpad 依次剥离 PKCS#7 与尾随零填充；两层都缺省时按原样返回。
func hongtaoUnpad(raw []byte) []byte {
	if len(raw) > 0 {
		pad := int(raw[len(raw)-1])
		if pad >= 1 && pad <= aes.BlockSize && pad <= len(raw) {
			stripped := true
			for _, value := range raw[len(raw)-pad:] {
				if int(value) != pad {
					stripped = false
					break
				}
			}
			if stripped {
				raw = raw[:len(raw)-pad]
			}
		}
	}
	return bytes.TrimRight(raw, "\x00")
}

func hongtaoEncrypt(payload map[string]any, stamp int64) (string, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(payload); err != nil {
		return "", err
	}
	raw := bytes.TrimRight(buffer.Bytes(), "\n")
	block, err := aes.NewCipher(hongtaoKey(stamp))
	if err != nil {
		return "", err
	}
	padded := hongtaoPad(raw, aes.BlockSize)
	out := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, []byte(hongtaoIV)).CryptBlocks(out, padded)
	return base64.StdEncoding.EncodeToString(out), nil
}

func hongtaoDecrypt(blob string, stamp int64) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(blob))
	if err != nil {
		return "", err
	}
	if len(raw) == 0 || len(raw)%aes.BlockSize != 0 {
		return "", errors.New("解密数据长度异常")
	}
	block, err := aes.NewCipher(hongtaoKey(stamp))
	if err != nil {
		return "", err
	}
	out := make([]byte, len(raw))
	cipher.NewCBCDecrypter(block, []byte(hongtaoIV)).CryptBlocks(out, raw)
	return string(hongtaoUnpad(out)), nil
}

// ---------------------------------------------------------------- 域名池

func (d *Downloader) hongtaoHostPath() string {
	if d.cfg.dataDir == "" {
		return ""
	}
	return filepath.Join(d.cfg.dataDir, hongtaoHostFile)
}

func (d *Downloader) loadHongtaoHosts() ([]string, bool) {
	path := d.hongtaoHostPath()
	if path == "" {
		return nil, false
	}
	content, err := os.ReadFile(path)
	if err != nil || len(content) == 0 {
		return nil, false
	}
	var state hongtaoHostState
	if json.Unmarshal(content, &state) != nil {
		return nil, false
	}
	if time.Since(state.UpdatedAt) > hongtaoHostTTL {
		return nil, false
	}
	var hosts []string
	for _, host := range state.Hosts {
		if address := hongtaoNormalizeHost(host); address != "" {
			hosts = append(hosts, address)
		}
	}
	return hosts, len(hosts) > 0
}

func (d *Downloader) storeHongtaoHosts(hosts []string) {
	if d.hongtaoHostPath() == "" {
		return
	}
	encoded, err := json.Marshal(hongtaoHostState{Hosts: hosts, UpdatedAt: time.Now()})
	if err != nil {
		return
	}
	if err := os.WriteFile(d.hongtaoHostPath(), encoded, 0o600); err != nil {
		return
	}
	d.recordDiagnostic(diagnosticEvent{
		Event:   "hongtao_hosts",
		Host:    hostOfAddress(hongtaoPrimaryHost),
		Message: fmt.Sprintf("红桃视频域名池更新为 %s", strings.Join(hosts, ", ")),
	})
}

func hongtaoNormalizeHost(host string) string {
	host = strings.TrimSpace(host)
	if host == "" {
		return ""
	}
	if !strings.Contains(host, "://") {
		host = "https://" + host
	}
	return strings.TrimRight(host, "/")
}

// hongtaoHostOrder 返回可用线路顺序：主域、缓存域名池、内置兜底域。
func (d *Downloader) hongtaoHostOrder() []string {
	order := make([]string, 0, 8)
	seen := map[string]bool{}
	add := func(host string) {
		address := hongtaoNormalizeHost(host)
		if address == "" || seen[address] {
			return
		}
		seen[address] = true
		order = append(order, address)
	}
	add(hongtaoPrimaryHost)
	if hosts, ok := d.loadHongtaoHosts(); ok {
		for _, host := range hosts {
			add(host)
		}
	}
	for _, host := range hongtaoFallbackHosts {
		add(host)
	}
	return order
}

// ---------------------------------------------------------------- 请求层

func hongtaoBasePayload() map[string]any {
	return map[string]any{
		"osLanguage": "zh_CN",
		"timezone":   "Asia/Shanghai",
		"phoneModel": "VER-AN10",
		"phoneBrand": "HONOR",
		"version":    hongtaoAppVersion,
		"osVersion":  "9",
		"channelId":  "",
		"deviceId":   hongtaoDeviceID,
		"pj":         "1",
	}
}

// hongtaoCall 发起一次加密请求：按线路顺序尝试，成功即返回解密后的 data。
func (d *Downloader) hongtaoCall(ctx context.Context, path string, extra map[string]any) (map[string]any, error) {
	payload := hongtaoBasePayload()
	for key, value := range extra {
		payload[key] = value
	}
	var lastErr error
	for _, host := range d.hongtaoHostOrder() {
		data, err := d.hongtaoCallHost(ctx, host, path, payload)
		if err == nil {
			return data, nil
		}
		lastErr = err
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	if lastErr == nil {
		lastErr = errors.New("红桃视频没有可用线路")
	}
	return nil, lastErr
}

func (d *Downloader) hongtaoCallHost(ctx context.Context, host, path string, payload map[string]any) (map[string]any, error) {
	stamp := time.Now().UnixMilli()
	blob, err := hongtaoEncrypt(payload, stamp)
	if err != nil {
		return nil, err
	}
	body, err := d.duanjuDo(ctx, duanjuRequest{
		Source:  sourceHongtaoVideo,
		Method:  http.MethodPost,
		Address: host + path,
		Referer: host + "/",
		Headers: map[string]string{
			"t":            strconv.FormatInt(stamp, 10),
			"content-type": "application/json",
			"bundleId":     hongtaoBundleID,
			"deviceId":     hongtaoDeviceID,
			"deviceType":   "Android",
			"userId":       "",
			"sessionId":    "",
			"encrypt":      "true",
			"Accept":       "application/json",
		},
		Body:    []byte(blob),
		Timeout: hongtaoRequestLimit,
	})
	if err != nil {
		return nil, err
	}
	var envelope struct {
		Code int             `json:"code"`
		Msg  string          `json:"msg"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return nil, errors.New("红桃视频返回的数据格式无法识别")
	}
	if envelope.Code != 10000 {
		message := strings.TrimSpace(envelope.Msg)
		if message == "" {
			message = "接口拒绝了本次请求"
		}
		return nil, fmt.Errorf("%s：%s", duanjuSourceName(sourceHongtaoVideo), message)
	}
	raw := strings.TrimSpace(string(envelope.Data))
	if raw == "" || raw == "null" || raw == "{}" {
		return map[string]any{}, nil
	}
	if strings.HasPrefix(raw, "\"") {
		var cipherText string
		if err := json.Unmarshal(envelope.Data, &cipherText); err != nil {
			return nil, errors.New("红桃视频响应密文无法解析")
		}
		plain, err := hongtaoDecrypt(cipherText, stamp)
		if err != nil {
			return nil, err
		}
		var decoded map[string]any
		if err := json.Unmarshal([]byte(plain), &decoded); err != nil {
			return nil, errors.New("红桃视频响应解密后格式异常")
		}
		return decoded, nil
	}
	var decoded map[string]any
	if err := json.Unmarshal(envelope.Data, &decoded); err != nil {
		return nil, errors.New("红桃视频响应格式异常")
	}
	return decoded, nil
}

// refreshHongtaoHosts 用 /ht/lchac 拉取域名池并落盘。
func (d *Downloader) refreshHongtaoHosts(ctx context.Context) {
	data, err := d.hongtaoCall(ctx, "/ht/lchac", nil)
	if err != nil {
		return
	}
	var hosts []string
	for _, entry := range duanjuFindList(data, "tmc") {
		switch typed := entry.(type) {
		case string:
			if address := hongtaoNormalizeHost(typed); address != "" {
				hosts = append(hosts, address)
			}
		case map[string]any:
			for _, key := range []string{"domain", "host", "url", "tmc"} {
				if address := hongtaoNormalizeHost(duanjuFindString(typed, key)); address != "" {
					hosts = append(hosts, address)
					break
				}
			}
		}
	}
	if len(hosts) == 0 {
		return
	}
	d.storeHongtaoHosts(hosts)
}
