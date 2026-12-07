package core

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/hex"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestProbeHongtaoFirstSegment 拉一个分片并解密落盘，用来量实际分辨率。
//
//	HG_PROBE_HTSEG=1 go test ./core/ -run TestProbeHongtaoFirstSegment -v
func TestProbeHongtaoFirstSegment(t *testing.T) {
	if os.Getenv("HG_PROBE_HTSEG") != "1" {
		t.Skip("set HG_PROBE_HTSEG=1")
	}
	downloader := &Downloader{cfg: Config{dataDir: t.TempDir(), Retries: 1, PageSize: 30},
		client: &http.Client{Timeout: 25 * time.Second}, limiter: newRequestLimiter(4, 0), providerHosts: map[string]string{}}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	found, err := downloader.searchHongtao(ctx, "妈妈")
	if err != nil || len(found) == 0 {
		t.Fatalf("搜索失败: %v", err)
	}
	_, chapters, err := downloader.fetchHongtaoDetail(ctx, found[0].SourceID)
	if err != nil || len(chapters) == 0 {
		t.Fatalf("详情失败: %v", err)
	}
	playURL := chapters[0].VideoURL
	body, err := downloader.fetchProviderText(ctx, playURL, hongtaoBaseURL+"/")
	if err != nil {
		t.Fatalf("m3u8 失败: %v", err)
	}
	parsed, err := url.Parse(playURL)
	if err != nil {
		t.Fatal(err)
	}
	base := parsed.Scheme + "://" + parsed.Host

	var keyURI, ivHex, segment string
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "#EXT-X-KEY") {
			if index := strings.Index(line, `URI="`); index >= 0 {
				rest := line[index+5:]
				keyURI = rest[:strings.Index(rest, `"`)]
			}
			if index := strings.Index(line, "IV=0x"); index >= 0 {
				ivHex = strings.TrimSpace(line[index+5:])
				if comma := strings.IndexByte(ivHex, ','); comma >= 0 {
					ivHex = ivHex[:comma]
				}
			}
		}
		if segment == "" && line != "" && !strings.HasPrefix(line, "#") {
			segment = line
		}
	}
	t.Logf("key=%s iv=%s seg=%s", truncate(keyURI, 60), ivHex, segment)
	if keyURI == "" || segment == "" {
		t.Fatalf("播放列表里没有加密 key 或分片")
	}

	keyData, err := downloader.fetchBinary(ctx, base+keyURI, hongtaoBaseURL+"/")
	if err != nil {
		t.Fatalf("取 key 失败: %v", err)
	}
	t.Logf("key %d 字节: %x", len(keyData), keyData)
	segData, err := downloader.fetchBinary(ctx, base+parsed.Path[:strings.LastIndex(parsed.Path, "/")+1]+segment, hongtaoBaseURL+"/")
	if err != nil {
		t.Fatalf("取分片失败: %v", err)
	}
	t.Logf("分片 %d 字节", len(segData))

	iv, err := hex.DecodeString(strings.TrimPrefix(ivHex, "0x"))
	if err != nil || len(iv) != aes.BlockSize {
		t.Fatalf("iv 异常: %v", err)
	}
	if len(segData)%aes.BlockSize != 0 {
		t.Fatalf("分片长度不是块整数倍: %d", len(segData))
	}
	// key 也可能被单字节异或（与封面同款处理），两种都试，用 TS 同步字节判定。
	variants := map[string][]byte{"raw": keyData}
	xored := make([]byte, len(keyData))
	for index, value := range keyData {
		xored[index] = value ^ 0x88
	}
	variants["xor88"] = xored
	bestName, bestPlain, bestScore := "", []byte(nil), -1.0
	for name, key := range variants {
		block, err := aes.NewCipher(key)
		if err != nil {
			continue
		}
		plain := make([]byte, len(segData))
		cipher.NewCBCDecrypter(block, iv).CryptBlocks(plain, plain)
		if unpadded, err := pkcs7Unpad(plain, aes.BlockSize); err == nil {
			plain = unpadded
		}
		score := tsSyncScore(plain)
		t.Logf("key=%s 同步率=%.2f 前4字节=%x", name, score, plain[:4])
		if score > bestScore {
			bestName, bestPlain, bestScore = name, plain, score
		}
	}
	if bestScore < 0.8 {
		t.Fatalf("两种 key 都没能还原出 TS 流（最高同步率 %.2f）", bestScore)
	}
	out := filepath.Join(os.TempDir(), "hongtao-first.ts")
	if err := os.WriteFile(out, bestPlain, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Logf("已解密落盘: %s (%d 字节, key=%s)", out, len(bestPlain), bestName)
}

// tsSyncScore 统计 188 字节包边界上 0x47 同步字节的比例。
func tsSyncScore(data []byte) float64 {
	if len(data) < 188*4 {
		return 0
	}
	total, hits := 0, 0
	for offset := 0; offset+188 <= len(data); offset += 188 {
		total++
		if data[offset] == 0x47 {
			hits++
		}
	}
	if total == 0 {
		return 0
	}
	return float64(hits) / float64(total)
}

// fetchBinary 取二进制内容（播放列表里的分片与密钥）。
func (downloader *Downloader) fetchBinary(ctx context.Context, address, referer string) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("User-Agent", duanjuUserAgent)
	if referer != "" {
		request.Header.Set("Referer", referer)
	}
	response, err := downloader.doMediaRequest(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	return io.ReadAll(io.LimitReader(response.Body, 8<<20))
}
