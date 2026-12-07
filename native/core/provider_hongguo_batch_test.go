package core

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// hongguoCaptureTransport 记录每次取流请求里的视频 ID 组，并返回构造好的响应。
type hongguoCaptureTransport struct {
	mu       sync.Mutex
	batches  [][]string
	expire   int64
	delay    time.Duration
	failBody string
}

func (transport *hongguoCaptureTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	body, _ := io.ReadAll(request.Body)
	var payload struct {
		Mixed map[string][]string `json:"mixed_video_id_map"`
	}
	_ = json.Unmarshal(body, &payload)
	ids := payload.Mixed["1004"]
	transport.mu.Lock()
	transport.batches = append(transport.batches, append([]string(nil), ids...))
	transport.mu.Unlock()
	if transport.delay > 0 {
		time.Sleep(transport.delay)
	}
	text := transport.failBody
	if text == "" {
		text = hongguoBatchResponse(ids, transport.expire)
	}
	return &http.Response{
		StatusCode:    http.StatusOK,
		Header:        http.Header{"Content-Type": []string{"application/json"}},
		Body:          io.NopCloser(strings.NewReader(text)),
		ContentLength: int64(len(text)),
		Request:       request,
	}, nil
}

func (transport *hongguoCaptureTransport) callCount() int {
	transport.mu.Lock()
	defer transport.mu.Unlock()
	return len(transport.batches)
}

func hongguoBatchResponse(videoIDs []string, expire int64) string {
	data := map[string]any{}
	for _, videoID := range videoIDs {
		data[videoID] = map[string]any{"expire_time": expire, "video_model": hongguoTestModel()}
	}
	raw, _ := json.Marshal(map[string]any{"code": 0, "data": data})
	return string(raw)
}

// hongguoTestModel 复刻真实响应：video_model 是嵌套的 JSON 字符串。
func hongguoTestModel() string {
	model := map[string]any{
		"video_duration": 120.5,
		"video_list": []any{map[string]any{
			"main_url": "https://video.example.test/ep.mp4",
			"video_meta": map[string]any{
				"definition": "720p", "vheight": "720", "vwidth": "1280", "codec_type": "h264",
			},
			"encrypt_info": map[string]any{
				"encrypt":           true,
				"encryption_method": "cenc-aes-ctr",
				"spade_a":           "kbwf8WW8L/N+ujnzQLsRxlqxEuFsmiLmWask+miDJvhqgiKRkQ==",
			},
		}},
	}
	raw, _ := json.Marshal(model)
	return string(raw)
}

func hongguoBatchDownloader(transport http.RoundTripper) *Downloader {
	d := &Downloader{
		cfg:           Config{dataDir: "", Retries: 1, PageSize: 30},
		client:        &http.Client{Transport: transport},
		limiter:       newRequestLimiter(8, 0),
		providerHosts: map[string]string{},
	}
	// 取流必须用一个已注册身份：本地随机身份会稳定空包，已经不再作为兜底。
	d.rememberHongguoMediaDevice("3117036618305921", "3117036618310017")
	return d
}

// seedHongguoDetail 往详情缓存写入一部剧的分集清单。
func seedHongguoDetail(d *Downloader, seriesID string, count int) []string {
	chapters := make([]Chapter, 0, count)
	ids := make([]string, 0, count)
	for index := 1; index <= count; index++ {
		videoID := "77000000000000" + strconv.Itoa(10000+index)
		ids = append(ids, videoID)
		chapters = append(chapters, Chapter{
			ID:       providerChapterID(sourceHongguo, seriesID, videoID),
			Source:   sourceHongguo,
			Title:    fmt.Sprintf("第%d集", index),
			VideoURL: "hongguo-cenc://" + videoID,
		})
	}
	client := d.hongguoClient()
	client.mu.Lock()
	client.details[seriesID] = hongguoDetailEntry{Drama: Drama{ID: seriesID}, Chapters: chapters}
	client.mu.Unlock()
	return ids
}

func TestHongguoVideoModelBatchPayload(t *testing.T) {
	raw, err := hongguoVideoModelBatchPayload([]string{"7700000000000010001", "7700000000000010002", "7700000000000010001"})
	if err != nil {
		t.Fatal(err)
	}
	var payload struct {
		Mixed map[string][]string `json:"mixed_video_id_map"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	ids := payload.Mixed["1004"]
	if len(ids) != 2 || ids[0] != "7700000000000010001" || ids[1] != "7700000000000010002" {
		t.Fatalf("批量请求体没有正确去重: %v", ids)
	}
	if !strings.Contains(string(raw), `"video_platform":1024`) {
		t.Fatalf("批量请求体缺少 video_platform: %s", raw)
	}
	if _, err := hongguoVideoModelBatchPayload(nil); err == nil {
		t.Fatal("空 ID 列表应当报错")
	}
}

func TestHongguoMediaBatchBuckets(t *testing.T) {
	d := hongguoBatchDownloader(&hongguoCaptureTransport{})
	const series = "770000000000001"
	ids := seedHongguoDetail(d, series, 10)

	batch, key := d.hongguoMediaBatch(series, ids[7])
	if key != series+"#1" {
		t.Fatalf("第 8 集应落在 1 号桶，实际 key=%s", key)
	}
	if len(batch) != 4 || batch[0] != ids[6] || batch[3] != ids[9] {
		t.Fatalf("桶内应为第 7-10 集，实际 %v", batch)
	}

	batch, key = d.hongguoMediaBatch(series, ids[0])
	if key != series+"#0" || len(batch) != hongguoMediaBatchSize {
		t.Fatalf("第 1 集应整桶 6 集，key=%s len=%d", key, len(batch))
	}

	if batch, key := d.hongguoMediaBatch("", ids[0]); key != "vid:"+ids[0] || len(batch) != 1 {
		t.Fatalf("缺少剧 ID 时应退化为单集，key=%s batch=%v", key, batch)
	}
}

func TestHongguoMediaBatchFetchesWholeBucketThenCaches(t *testing.T) {
	transport := &hongguoCaptureTransport{expire: time.Now().Add(30 * time.Minute).Unix()}
	d := hongguoBatchDownloader(transport)
	const series = "770000000000002"
	ids := seedHongguoDetail(d, series, 8)

	media, err := d.resolveHongguoSignedMediaForEpisode(context.Background(), series, ids[0])
	if err != nil {
		t.Fatal(err)
	}
	if media.URL != "https://video.example.test/ep.mp4" || media.Quality != 720 {
		t.Fatalf("取流结果异常: %+v", media)
	}
	if len(media.CENCKey) != 16 {
		t.Fatalf("应解出 16 字节 CENC 密钥，实际 %d", len(media.CENCKey))
	}
	if transport.callCount() != 1 {
		t.Fatalf("一次请求应覆盖整桶，实际 %d 次", transport.callCount())
	}
	if got := transport.batches[0]; len(got) != hongguoMediaBatchSize {
		t.Fatalf("首次请求应带 6 集，实际 %v", got)
	}
	// 同桶内的其他集直接命中缓存，不再请求。
	if _, err := d.resolveHongguoSignedMediaForEpisode(context.Background(), series, ids[3]); err != nil {
		t.Fatal(err)
	}
	if transport.callCount() != 1 {
		t.Fatalf("缓存命中后不应再请求，实际 %d 次", transport.callCount())
	}
	// 换到下一个桶才会发第二次请求。
	if _, err := d.resolveHongguoSignedMediaForEpisode(context.Background(), series, ids[7]); err != nil {
		t.Fatal(err)
	}
	if transport.callCount() != 2 {
		t.Fatalf("跨桶应发第二次请求，实际 %d 次", transport.callCount())
	}
}

func TestHongguoMediaBatchConcurrentSharesOneRequest(t *testing.T) {
	transport := &hongguoCaptureTransport{expire: time.Now().Add(30 * time.Minute).Unix(), delay: 60 * time.Millisecond}
	d := hongguoBatchDownloader(transport)
	const series = "770000000000003"
	ids := seedHongguoDetail(d, series, hongguoMediaBatchSize)

	var wait sync.WaitGroup
	errs := make([]error, len(ids))
	for index := range ids {
		wait.Add(1)
		go func(position int) {
			defer wait.Done()
			_, errs[position] = d.resolveHongguoSignedMediaForEpisode(context.Background(), series, ids[position])
		}(index)
	}
	wait.Wait()
	for index, err := range errs {
		if err != nil {
			t.Fatalf("第 %d 集取流失败: %v", index+1, err)
		}
	}
	if transport.callCount() != 1 {
		t.Fatalf("同桶并发应合并成 1 次请求，实际 %d 次: %v", transport.callCount(), transport.batches)
	}
}

func TestHongguoMediaCacheExpiry(t *testing.T) {
	transport := &hongguoCaptureTransport{expire: time.Now().Add(-time.Minute).Unix()}
	d := hongguoBatchDownloader(transport)
	const series = "770000000000004"
	ids := seedHongguoDetail(d, series, 2)

	if _, err := d.resolveHongguoSignedMediaForEpisode(context.Background(), series, ids[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := d.resolveHongguoSignedMediaForEpisode(context.Background(), series, ids[0]); err != nil {
		t.Fatal(err)
	}
	if transport.callCount() < 2 {
		t.Fatalf("已过期的缓存必须重新请求，实际只发了 %d 次", transport.callCount())
	}
}
