package core

import (
	"fmt"
	"strconv"
	"testing"
	"time"
)

// 取流风控失败必须能被识别，否则红果会被误判成「源不可用」。
func TestHongguoRiskFailureDetected(t *testing.T) {
	wrapped := fmt.Errorf("红果该集没有可用线路：%w；%w", errHongguoEmptyBody, fmt.Errorf("网页线路失败"))
	if !hongguoRiskFailure(wrapped) {
		t.Fatal("包装后的取流空包应被识别为风控")
	}
	if !hongguoRiskFailure(fmt.Errorf("外层：%w", errHongguoMediaCircuitOpen)) {
		t.Fatal("熔断错误应被识别为风控")
	}
	if hongguoRiskFailure(fmt.Errorf("i/o timeout")) {
		t.Fatal("网络超时不应算作风控")
	}
	if hongguoRiskFailure(nil) {
		t.Fatal("nil 不应算作风控")
	}
}

// 取流缓存满了不能整体清空：应只删过期与最旧的一部分，热数据保留。
func TestPruneHongguoMediaCacheKeepsNewest(t *testing.T) {
	now := time.Now()
	client := &hongguoAppClient{media: map[string]hongguoMediaCacheEntry{}}
	for index := 0; index < hongguoMediaCacheLimit; index++ {
		expires := now.Add(time.Hour)
		if index%2 == 0 {
			expires = now.Add(-time.Minute)
		}
		client.media[strconv.Itoa(index)] = hongguoMediaCacheEntry{expiresAt: expires}
	}
	pruneHongguoMediaCache(client, now)
	if len(client.media) >= hongguoMediaCacheLimit {
		t.Fatalf("应淘汰到阈值以下，实际 %d", len(client.media))
	}
	if _, ok := client.media["1"]; !ok {
		t.Fatal("未过期条目不应被删除")
	}
	for id, entry := range client.media {
		if entry.expiresAt.Before(now) {
			t.Fatalf("过期条目 %s 未被清理", id)
		}
	}
}

// 详情缓存同理：批量补资料时不应整体清空导致重复请求。
func TestPruneHongguoDetailCacheKeepsNewest(t *testing.T) {
	now := time.Now()
	client := &hongguoAppClient{details: map[string]hongguoDetailEntry{}}
	for index := 0; index < hongguoDetailCacheLimit; index++ {
		expires := now.Add(5 * time.Minute)
		if index%2 == 0 {
			expires = now.Add(-time.Minute)
		}
		client.details[strconv.Itoa(index)] = hongguoDetailEntry{ExpiresAt: expires}
	}
	pruneHongguoDetailCache(client, now)
	if len(client.details) >= hongguoDetailCacheLimit {
		t.Fatalf("应淘汰到阈值以下，实际 %d", len(client.details))
	}
	if _, ok := client.details["1"]; !ok {
		t.Fatal("未过期详情不应被删除")
	}
}
