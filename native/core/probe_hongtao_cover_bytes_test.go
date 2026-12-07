package core

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

// TestProbeHongtaoCoverBytes 针对解码失败的条目，打印封面原始字节并反推编码方式。
//
//	HG_PROBE_HTCOVERBYTES=1 HG_PROBE_HTIDS=628064,585306 go test ./core/ -run TestProbeHongtaoCoverBytes -v
func TestProbeHongtaoCoverBytes(t *testing.T) {
	if os.Getenv("HG_PROBE_HTCOVERBYTES") != "1" {
		t.Skip("set HG_PROBE_HTCOVERBYTES=1")
	}
	ids := strings.Split(os.Getenv("HG_PROBE_HTIDS"), ",")
	if len(ids) == 0 || strings.TrimSpace(ids[0]) == "" {
		t.Fatal("需要 HG_PROBE_HTIDS")
	}
	downloader := &Downloader{cfg: Config{dataDir: t.TempDir(), Retries: 1, PageSize: 30},
		client: &http.Client{Timeout: 25 * time.Second}, limiter: newRequestLimiter(3, 0), providerHosts: map[string]string{}}
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()

	magics := map[string][]byte{
		"JPEG": {0xff, 0xd8, 0xff},
		"PNG":  {0x89, 'P', 'N', 'G'},
		"GIF":  {'G', 'I', 'F'},
		"WEBP": {'R', 'I', 'F', 'F'},
		"HEIC": {0x00, 0x00, 0x00},
	}
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		drama, _, detailErr := downloader.fetchHongtaoDetail(ctx, id)
		if detailErr != nil {
			t.Logf("[%s] 详情失败: %v", id, detailErr)
			continue
		}
		cover, _ := drama.Cover.(string)
		t.Logf("[%s] %s 封面=%s", id, drama.Tags, truncate(cover, 110))
		if cover == "" {
			continue
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, cover, nil)
		if err != nil {
			t.Logf("  构造请求失败: %v", err)
			continue
		}
		request.Header.Set("User-Agent", duanjuUserAgent)
		response, err := downloader.client.Do(request)
		if err != nil {
			t.Logf("  下载失败: %v", err)
			continue
		}
		data, _ := io.ReadAll(io.LimitReader(response.Body, 4<<20))
		response.Body.Close()
		t.Logf("  HTTP %d %d 字节 type=%s", response.StatusCode, len(data), response.Header.Get("Content-Type"))
		if len(data) < 16 {
			t.Logf("  内容过短，前若干字节: %x", data)
			continue
		}
		t.Logf("  前16字节: %x", data[:16])
		t.Logf("  直接是图片: %v", nativeIsCoverImage(data))
		t.Logf("  现有解码后是图片: %v", nativeIsCoverImage(nativeDecodeCover(data)))

		// 反推单字节异或 key：用常见图片头试
		hit := ""
		for name, magic := range magics {
			if name == "HEIC" {
				continue
			}
			key := data[0] ^ magic[0]
			if key == 0 {
				continue
			}
			matched := true
			for index, want := range magic {
				if data[index]^key != want {
					matched = false
					break
				}
			}
			if matched {
				hit = fmt.Sprintf("%s(key=0x%02x)", name, key)
				break
			}
		}
		if hit == "" {
			// 全 key 扫描：看是否存在任何单字节异或能还原成 JPEG
			for key := 1; key < 256; key++ {
				if data[0]^byte(key) == 0xff && data[1]^byte(key) == 0xd8 && data[2]^byte(key) == 0xff {
					hit = fmt.Sprintf("JPEG(key=0x%02x, 尾部=%02x%02x)", key, data[len(data)-2]^byte(key), data[len(data)-1]^byte(key))
					break
				}
			}
		}
		if hit == "" {
			hit = "单字节异或还原不成立"
		}
		t.Logf("  反推结果: %s", hit)
		time.Sleep(300 * time.Millisecond)
	}
}
