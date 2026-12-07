package core

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSourceReachabilityCountsFailuresAndResets(t *testing.T) {
	engine := &nativeEngine{}
	source := sourceHuaguo
	if !engine.sourceUsable(source) {
		t.Fatal("未知状态的源应默认可用")
	}
	failure := errors.New("入口异常（HTTP 502）")
	for round := 0; round < nativeReachFailureLimit; round++ {
		engine.noteSourceOutcome(source, failure)
	}
	if engine.sourceUsable(source) {
		t.Fatalf("连续失败 %d 次后应判为不可用", nativeReachFailureLimit)
	}
	record := engine.sourceReachability(source)
	if record.Failures != nativeReachFailureLimit || record.State != nativeReachStateDown {
		t.Fatalf("失败计数异常: %+v", record)
	}
	engine.noteSourceOutcome(source, nil)
	record = engine.sourceReachability(source)
	if !engine.sourceUsable(source) || record.Failures != 0 || record.State != nativeReachStateOK {
		t.Fatalf("一次成功应清零: %+v", record)
	}
}

func TestSourceReachabilityKeepsPinnedSources(t *testing.T) {
	engine := &nativeEngine{}
	for round := 0; round < nativeReachFailureLimit+2; round++ {
		engine.noteSourceOutcome(sourceHongguo, errors.New("入口连接超时"))
	}
	if !engine.sourceUsable(sourceHongguo) {
		t.Fatal("红果是主源，失败也不应在 UI 判为不可用")
	}
}

func TestSourceReachabilityIgnoresCancellation(t *testing.T) {
	engine := &nativeEngine{}
	engine.noteSourceOutcome(sourceHuaguo, context.Canceled)
	engine.noteSourceOutcome(sourceHuaguo, context.DeadlineExceeded)
	record := engine.sourceReachability(sourceHuaguo)
	if record.Failures != 0 {
		t.Fatalf("主动取消不该扣分，实际失败 %d 次", record.Failures)
	}
}

func TestSourceReachabilityPersistsAcrossRestart(t *testing.T) {
	previous := buildAllSources
	buildAllSources = "true"
	defer func() { buildAllSources = previous }()
	directory := t.TempDir()
	first := &nativeEngine{directory: directory}
	for round := 0; round < nativeReachFailureLimit; round++ {
		first.noteSourceOutcome(sourceHuaguo, errors.New("入口异常（HTTP 502）"))
	}
	first.noteSourceOutcome(sourceWuguo, nil)
	path := filepath.Join(directory, nativeReachFileName)
	if _, err := os.ReadFile(path); err != nil {
		t.Fatalf("巡检结论未落盘: %v", err)
	}
	second := &nativeEngine{directory: directory}
	second.loadSourceReachability()
	if second.sourceUsable(sourceHuaguo) {
		t.Fatal("重启后应恢复不可用状态")
	}
	if !second.sourceUsable(sourceWuguo) {
		t.Fatal("重启后应恢复可用状态")
	}
}

func TestProbeSourceAddressClassifies(t *testing.T) {
	cases := []struct {
		name   string
		status int
		want   string
		ok     bool
	}{
		{"正常", http.StatusOK, nativeReachStateOK, true},
		{"重定向", http.StatusMovedPermanently, nativeReachStateOK, true},
		{"被拦截", http.StatusForbidden, nativeReachStateBlocked, false},
		{"限流", http.StatusTooManyRequests, nativeReachStateBlocked, false},
		{"网关错误", http.StatusBadGateway, nativeReachStateDown, false},
		{"服务不可用", http.StatusServiceUnavailable, nativeReachStateDown, false},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
				writer.WriteHeader(test.status)
			}))
			defer server.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			result := probeSourceAddress(ctx, server.URL)
			if result.record.State != test.want || result.ok != test.ok {
				t.Fatalf("HTTP %d => %s/%v，期望 %s/%v（%s）",
					test.status, result.record.State, result.ok, test.want, test.ok, result.record.Message)
			}
			if result.record.Host == "" {
				t.Fatal("应记录探测的主机名")
			}
		})
	}
}

func TestProbeSourceAddressReportsNetworkFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	address := server.URL
	server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	result := probeSourceAddress(ctx, address)
	if result.ok || result.record.State != nativeReachStateDown {
		t.Fatalf("连接被拒应判为不可达，实际 %+v", result.record)
	}
	if result.record.Message == "" {
		t.Fatal("应给出失败原因")
	}
}

func TestSourceReachabilitySnapshotSortsUnusableLast(t *testing.T) {
	engine := &nativeEngine{}
	for round := 0; round < nativeReachFailureLimit; round++ {
		engine.noteSourceOutcome(sourceHuaguo, errors.New("入口异常（HTTP 502）"))
	}
	engine.noteSourceOutcome(sourceWuguo, nil)
	items := engine.sourceReachabilitySnapshot()
	if len(items) == 0 {
		t.Fatal("快照为空")
	}
	seenUnusable := false
	for _, item := range items {
		if item.Source == sourceHuaguo {
			if item.Usable {
				t.Fatal("失败源在快照里应标记为不可用")
			}
			seenUnusable = true
			continue
		}
		if seenUnusable {
			t.Fatalf("不可用源应排在最后，%s 出现在它之后", item.Source)
		}
		if item.Source == sourceWuguo && !item.Usable {
			t.Fatal("成功源应标记为可用")
		}
	}
}

func TestSourceReachabilityDispatchOutcome(t *testing.T) {
	engine := &nativeEngine{}
	failure := errors.New("入口异常（HTTP 502）")
	// 首页抓取失败要计数。
	engine.noteDispatchOutcome(nativeInput{Action: "catalog", Source: sourceHuaguo, Page: 1}, failure)
	if got := engine.sourceReachability(sourceHuaguo).Failures; got != 1 {
		t.Fatalf("目录首页失败应计数，实际 %d", got)
	}
	// 搜索失败、翻页失败不计：那是查询问题，不是源的问题。
	engine.noteDispatchOutcome(nativeInput{Action: "catalog", Source: sourceHuaguo, Page: 1, Query: "测试"}, failure)
	engine.noteDispatchOutcome(nativeInput{Action: "catalog", Source: sourceHuaguo, Page: 3}, failure)
	// 与源可用性无关的命令不计。
	engine.noteDispatchOutcome(nativeInput{Action: "downloads"}, failure)
	if got := engine.sourceReachability(sourceHuaguo).Failures; got != 1 {
		t.Fatalf("搜索/翻页/无关命令不应计数，实际 %d", got)
	}
	// 详情失败按剧集 ID 归属到对应源。
	engine.noteDispatchOutcome(nativeInput{
		Action: "detail",
		Drama:  nativeDrama{ID: providerDramaID(sourceWuguo, "7700000000000000001")},
	}, failure)
	if got := engine.sourceReachability(sourceWuguo).Failures; got != 1 {
		t.Fatalf("详情失败应计入对应源，实际 %d", got)
	}
	// 成功后清零。
	engine.noteDispatchOutcome(nativeInput{Action: "catalog", Source: sourceHuaguo, Page: 1}, nil)
	if got := engine.sourceReachability(sourceHuaguo); got.Failures != 0 || got.State != nativeReachStateOK {
		t.Fatalf("成功应清零: %+v", got)
	}
}
