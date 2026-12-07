package core

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestProbeLivePlayback 实测红果取流（联网）。仅当 HG_PROBE=1 时运行。
func TestProbeLivePlayback(t *testing.T) {
	if os.Getenv("HG_PROBE") != "1" {
		t.Skip("set HG_PROBE=1 to run live probe")
	}
	const vid = "7700158026468035646"
	d := &Downloader{cfg: Config{dataDir: t.TempDir(), Retries: 1, PageSize: 30}, client: &http.Client{Timeout: 30 * time.Second}, limiter: newRequestLimiter(3, 0), providerHosts: map[string]string{}}
	ok := 0
	for round := 0; round < 3; round++ {
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		media, err := d.resolveHongguoSignedMedia(ctx, vid)
		cancel()
		if err != nil {
			t.Logf("round %d FAIL: %v", round, err)
			continue
		}
		ok++
		t.Logf("round %d OK quality=%d variants=%d", round, media.Quality, len(media.Variants))
	}
	t.Logf("success %d/3", ok)
}

func gzipBytes(in []byte) []byte {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, _ = zw.Write(in)
	_ = zw.Close()
	return buf.Bytes()
}

// hongguoPreloadPayload 复刻真实 App 的 preload 请求体。
func hongguoPreloadPayload(videoID string) []byte {
	payload := map[string]any{
		"biz_param": map[string]any{
			"detail_page_version":       0,
			"device_level":              3,
			"disable_digg_stat":         false,
			"disable_video_relate_book": false,
			"need_all_video_definition": true,
			"need_mp4_align":            false,
			"use_os_player":             false,
			"use_server_dns":            false,
			"video_platform":            1024,
		},
		"dr_scene":           "preload",
		"mixed_video_id_map": map[string]any{"1004": []string{videoID}},
	}
	out, _ := json.Marshal(payload)
	return out
}

func probeVariant(t *testing.T, d *Downloader, vid, path string, preload bool, rounds int) {
	var plain []byte
	if preload {
		plain = hongguoPreloadPayload(vid)
	} else {
		plain, _ = hongguoVideoModelPayload(vid)
	}
	ok := 0
	for i := 0; i < rounds; i++ {
		body := plain
		if preload {
			body = gzipBytes(plain)
		}
		deviceID, installID := d.hongguoMediaDevice()
		address, headers := hgv3SignAppPost(hongguoAppBaseURL+path, body, deviceID, installID)
		if preload {
			headers["Content-Encoding"] = "gzip"
		}
		req, err := http.NewRequest(http.MethodPost, address, bytes.NewReader(body))
		if err != nil {
			t.Logf("[%s] build err %v", path, err)
			continue
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := d.client.Do(req)
		if err != nil {
			t.Logf("[%s] #%d net err %v", path, i, err)
			time.Sleep(time.Second)
			continue
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if len(raw) == 0 {
			t.Logf("[%s] #%d EMPTY (http %d)", path, i, resp.StatusCode)
		} else {
			var result map[string]any
			_ = json.Unmarshal(raw, &result)
			if entry, _ := nestedMap(result, "data")[vid].(map[string]any); len(entry) == 0 {
				t.Logf("[%s] #%d %dB 但无该 vid 数据", path, i, len(raw))
			} else {
				ok++
				t.Logf("[%s] #%d OK %dB", path, i, len(raw))
			}
		}
		time.Sleep(1200 * time.Millisecond)
	}
	t.Logf("== %s preload=%v => %d/%d", path, preload, ok, rounds)
}

func TestProbeLiveAB(t *testing.T) {
	if os.Getenv("HG_PROBE_AB") != "1" {
		t.Skip("set HG_PROBE_AB=1 to run A/B probe")
	}
	const vid = "7700158026468035646"
	d := &Downloader{cfg: Config{dataDir: t.TempDir(), Retries: 1, PageSize: 30}, client: &http.Client{Timeout: 30 * time.Second}, limiter: newRequestLimiter(3, 0), providerHosts: map[string]string{}}
	probeVariant(t, d, vid, "/novel/player/multi_video_model/v1/", false, 6)
	time.Sleep(2 * time.Second)
	probeVariant(t, d, vid, "/novel/player/multi_video_model/preload/v1", true, 6)
}

// hongguoCountTransport 统计取流接口的真实请求次数。
type hongguoCountTransport struct {
	inner http.RoundTripper
	mu    sync.Mutex
	media int
	other int
}

func (transport *hongguoCountTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	transport.mu.Lock()
	if strings.Contains(request.URL.Path, "multi_video_model") {
		transport.media++
	} else {
		transport.other++
	}
	transport.mu.Unlock()
	return transport.inner.RoundTrip(request)
}

func (transport *hongguoCountTransport) counts() (int, int) {
	transport.mu.Lock()
	defer transport.mu.Unlock()
	return transport.media, transport.other
}

// TestProbeLiveBatch 联网验证批量预取：一次请求覆盖整桶，后续集直接命中缓存。
func TestProbeLiveBatch(t *testing.T) {
	if os.Getenv("HG_PROBE_BATCH") != "1" {
		t.Skip("set HG_PROBE_BATCH=1 to run live batch probe")
	}
	series := os.Getenv("HG_PROBE_SERIES")
	if series == "" {
		series = "7700153197393890366"
	}
	counter := &hongguoCountTransport{inner: http.DefaultTransport}
	d := &Downloader{cfg: Config{dataDir: t.TempDir(), Retries: 1, PageSize: 30},
		client: &http.Client{Transport: counter, Timeout: 40 * time.Second}, limiter: newRequestLimiter(4, 0), providerHosts: map[string]string{}}

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	detail, err := d.hongguoAppDetail(ctx, series)
	if err != nil {
		t.Fatalf("详情失败: %v", err)
	}
	t.Logf("详情：%s，共 %d 集", detail.Drama.Title, len(detail.Chapters))
	if len(detail.Chapters) == 0 {
		t.Fatal("详情没有分集")
	}
	ids := make([]string, 0, 6)
	for index := 0; index < 6 && index < len(detail.Chapters); index++ {
		ids = append(ids, strings.TrimPrefix(detail.Chapters[index].VideoURL, "hongguo-cenc://"))
	}
	for position, videoID := range ids {
		media, err := d.resolveHongguoSignedMediaForEpisode(ctx, series, videoID)
		mediaRequests, _ := counter.counts()
		if err != nil {
			t.Logf("第 %d 集失败（累计取流请求 %d 次）: %v", position+1, mediaRequests, err)
			continue
		}
		t.Logf("第 %d 集 OK 质量=%dp 变体=%d key=%x（累计取流请求 %d 次）",
			position+1, media.Quality, len(media.Variants), media.CENCKey, mediaRequests)
	}
	mediaRequests, other := counter.counts()
	t.Logf("合计：取流请求 %d 次 / 其他请求 %d 次，缓存 %d 集", mediaRequests, other, len(d.hongguoClient().media))
}

// TestProbeLiveDetail 对比旧签名通道与真实 App 参数在 video_detail 上的差异。
func TestProbeLiveDetail(t *testing.T) {
	if os.Getenv("HG_PROBE_DETAIL") != "1" {
		t.Skip("set HG_PROBE_DETAIL=1 to run live detail probe")
	}
	const series = "7700153197393890366"
	d := &Downloader{cfg: Config{dataDir: t.TempDir(), Retries: 1, PageSize: 30},
		client: &http.Client{Timeout: 30 * time.Second}, limiter: newRequestLimiter(4, 0), providerHosts: map[string]string{}}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if result, err := d.hongguoAppRequest(ctx, http.MethodPost, "/novel/player/video_detail/v1/", nil, map[string]any{"series_id": series}); err != nil {
		t.Logf("旧通道(biz_param 缺省) 失败: %v", err)
	} else {
		t.Logf("旧通道(biz_param 缺省) 返回 %d 层键: %v", len(result), mapKeys(result))
	}

	bodies := map[string]string{
		"仅 series_id":         `{"series_id":"` + series + `"}`,
		"真实 App biz_param":    `{"biz_param":{"caller_scene":"three_col","detail_page_version":0,"disable_digg_stat":false,"disable_video_relate_book":false,"need_all_video_definition":false,"need_mp4_align":false,"screen_width_px":"1440","source":4,"use_os_player":false,"use_server_dns":false,"video_id_type":1},"series_id":"` + series + `"}`,
		"简化 biz_param+source": `{"biz_param":{"detail_page_version":0,"source":4,"use_os_player":false,"use_server_dns":false},"series_id":"` + series + `"}`,
	}
	order := []string{"仅 series_id", "真实 App biz_param", "简化 biz_param+source"}
	for _, name := range order {
		payload := []byte(bodies[name])
		deviceID, installID := d.hongguoMediaDevice()
		address, headers := hgv3SignAppPost(hongguoAppBaseURL+"/novel/player/video_detail/v1/", payload, deviceID, installID)
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, address, bytes.NewReader(payload))
		if err != nil {
			t.Fatalf("构造失败: %v", err)
		}
		for key, value := range headers {
			request.Header.Set(key, value)
		}
		response, err := d.client.Do(request)
		if err != nil {
			t.Logf("[%s] 网络错误: %v", name, err)
			continue
		}
		raw, _ := io.ReadAll(response.Body)
		response.Body.Close()
		detail := ""
		if len(raw) > 0 {
			var parsed map[string]any
			if json.Unmarshal(raw, &parsed) == nil {
				data := nestedMap(parsed, "data", "video_data")
				detail = fmt.Sprintf("剧名=%v 集数=%v", mapString(data, "series_title"), mapString(data, "episode_cnt"))
			}
		}
		t.Logf("[%s] http=%d 长度=%d %s", name, response.StatusCode, len(raw), detail)
	}
}

func mapKeys(input map[string]any) []string {
	keys := make([]string, 0, len(input))
	for key := range input {
		keys = append(keys, key)
	}
	return keys
}

// TestProbeLiveSearch 联网验证搜索可用性。
func TestProbeLiveSearch(t *testing.T) {
	if os.Getenv("HG_PROBE_SEARCH") != "1" {
		t.Skip("set HG_PROBE_SEARCH=1 to run live search probe")
	}
	keyword := os.Getenv("HG_PROBE_KEYWORD")
	if keyword == "" {
		keyword = "反派"
	}
	d := &Downloader{cfg: Config{dataDir: t.TempDir(), Retries: 1, PageSize: 30},
		client: &http.Client{Timeout: 30 * time.Second}, limiter: newRequestLimiter(4, 0), providerHosts: map[string]string{}}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	entry, err := d.searchHongguoDramas(ctx, keyword)
	if err != nil {
		t.Fatalf("搜索失败: %v", err)
	}
	t.Logf("关键字 %q：共 %d 部（返回 %d 部）", keyword, entry.Total, len(entry.Dramas))
	for index, drama := range entry.Dramas {
		if index >= 12 {
			break
		}
		t.Logf("  %2d. %s  id=%s 集数=%v", index+1, drama.Title, drama.ID, drama.EpisodeCount)
	}
}

// TestProbeDownloadEpisode 端到端下载指定剧的指定集，并用 ffmpeg 验证解密后能解出画面。
func TestProbeDownloadEpisode(t *testing.T) {
	if os.Getenv("HG_PROBE_DL") != "1" {
		t.Skip("set HG_PROBE_DL=1 to run live download probe")
	}
	series := os.Getenv("HG_PROBE_SERIES")
	if series == "" {
		series = "7696063519455726617"
	}
	episode := 9
	if raw := os.Getenv("HG_PROBE_EP"); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			episode = parsed
		}
	}
	d := &Downloader{cfg: Config{dataDir: t.TempDir(), Retries: 1, PageSize: 30},
		client: &http.Client{Timeout: 60 * time.Second}, limiter: newRequestLimiter(4, 0), providerHosts: map[string]string{}}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Second)
	defer cancel()

	detail, err := d.hongguoAppDetail(ctx, series)
	if err != nil {
		t.Fatalf("详情失败: %v", err)
	}
	if episode > len(detail.Chapters) {
		t.Fatalf("第 %d 集超出范围（共 %d 集）", episode, len(detail.Chapters))
	}
	chapter := detail.Chapters[episode-1]
	videoID := strings.TrimPrefix(chapter.VideoURL, "hongguo-cenc://")
	t.Logf("目标：《%s》第 %d 集 vid=%s", detail.Drama.Title, episode, videoID)

	media, err := d.resolveHongguoSignedMediaForEpisode(ctx, series, videoID)
	if err != nil {
		t.Fatalf("取流失败: %v", err)
	}
	t.Logf("取流成功：%dp 密钥=%x", media.Quality, media.CENCKey)

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, media.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("User-Agent", hongguoAppUserAgent)
	response, err := d.client.Do(request)
	if err != nil {
		t.Fatalf("下载失败: %v", err)
	}
	defer response.Body.Close()
	path := filepath.Join(os.TempDir(), "probe_ep.mp4")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	written, err := io.Copy(file, response.Body)
	file.Close()
	if err != nil {
		t.Fatalf("落盘失败: %v", err)
	}
	t.Logf("下载完成：http=%d %d 字节 -> %s", response.StatusCode, written, path)

	if len(media.CENCKey) == 0 {
		t.Log("该集未加密")
		return
	}
	frame := filepath.Join(os.TempDir(), "probe_frame.jpg")
	cmd := exec.Command(probeFFmpegPath(), "-hide_banner", "-loglevel", "error",
		"-decryption_key", hex.EncodeToString(media.CENCKey), "-i", path,
		"-vf", "select=eq(n\\,120)", "-frames:v", "1", "-y", frame)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("解密抽帧失败: %v %s", err, output)
	}
	info, err := os.Stat(frame)
	if err != nil || info.Size() < 4096 {
		t.Fatalf("抽帧结果异常: %v size=%d", err, info.Size())
	}
	t.Logf("解密验证通过：抽帧 %d 字节 -> %s", info.Size(), frame)
}

func probeFFmpegPath() string {
	if custom := os.Getenv("HG_FFMPEG"); custom != "" {
		return custom
	}
	return `D://dev//guoapp//native//tools//ffmpeg.exe`
}
