package core

import (
	"context"
	"encoding/json"
	"os"
	"sort"
	"testing"
	"time"
)

// TestProbeDetailShape 打印详情响应的字段形状，用来确认「合集/类型」相关字段是否存在。
// 只读详情接口，不触发取流额度。HG_DETAIL_SHAPE=1 go test -run TestProbeDetailShape -v
func TestProbeDetailShape(t *testing.T) {
	if os.Getenv("HG_DETAIL_SHAPE") != "1" {
		t.Skip("set HG_DETAIL_SHAPE=1 to dump detail shape")
	}
	series := os.Getenv("HG_RISK_SERIES")
	if series == "" {
		series = "7696063519455726617"
	}
	engine, err := newNativeEngine(t.TempDir())
	if err != nil {
		t.Fatalf("引擎初始化失败: %v", err)
	}
	defer engine.downloads.close()
	d := engine.downloader
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	payload, _ := json.Marshal(map[string]any{"series_id": series})
	result, err := d.hongguoAppSignedPost(ctx, "/novel/player/video_detail/v1/", payload)
	if err != nil {
		t.Fatalf("详情失败: %v", err)
	}
	detail := nestedMap(result, "data", "video_data")
	keys := make([]string, 0, len(detail))
	for key := range detail {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	t.Logf("video_data 字段(%d): %v", len(keys), keys)
	for _, key := range []string{"content_type", "sub_type", "series_type", "is_album", "album_id", "category", "video_tab", "type"} {
		if value, found := detail[key]; found {
			t.Logf("  %s = %v", key, value)
		}
	}
	rows := anyList(detail["video_list"])
	t.Logf("video_list 条数=%d", len(rows))
	if album := mapString(detail, "related_album_id"); album != "" {
		t.Logf("related_album_id = %s", album)
	}
	rowTypes := map[string]int{}
	for _, row := range rows {
		item, _ := row.(map[string]any)
		key := mapString(item, "content_type")
		rowTypes[key]++
	}
	t.Logf("video_list content_type 分布 = %v", rowTypes)
	if len(rows) > 0 {
		first, _ := rows[0].(map[string]any)
		itemKeys := make([]string, 0, len(first))
		for key := range first {
			itemKeys = append(itemKeys, key)
		}
		sort.Strings(itemKeys)
		t.Logf("video_list[0] 字段(%d): %v", len(itemKeys), itemKeys)
		for key, value := range first {
			switch value.(type) {
			case string, float64, bool, nil:
				if key != "vid" && key != "series_id" {
					t.Logf("  %s = %v", key, value)
				}
			}
		}
	}
}
