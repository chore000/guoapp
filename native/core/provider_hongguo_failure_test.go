package core

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// 报错要能让用户分清「限流 / 风控冷却 / 空包 / 编码 / 其他」，
// 不能再把所有失败都说成「网关拦截」。
func TestHongguoFailureMessageClassifies(t *testing.T) {
	downloader := &Downloader{cfg: Config{dataDir: t.TempDir()}, providerHosts: map[string]string{}}
	cases := []struct {
		name string
		err  error
		want string
		kind string
	}{
		{"注册限流", errHongguoIdentityUnavailable, "设备注册触发限流", hongguoFailureIdentity},
		{"线路熔断", errHongguoMediaCircuitOpen, "线路暂不可用", hongguoFailureCircuit},
		{"空包", errHongguoEmptyBody, "空包", hongguoFailureEmptyBody},
		{"编码不支持", errHongguoCodecUnsupported, "H.266", hongguoFailureCodec},
		{"其他", errors.New("dial tcp: i/o timeout"), "红果取流失败", hongguoFailureUnknown},
	}
	for _, test := range cases {
		if kind := hongguoMediaFailureKind(test.err); kind != test.kind {
			t.Fatalf("%s 归类 = %s, want %s", test.name, kind, test.kind)
		}
		message := downloader.hongguoMediaFailureMessage(test.err)
		if !strings.Contains(message, test.want) {
			t.Fatalf("%s 提示 = %q, 应包含 %q", test.name, message, test.want)
		}
	}
}

// 包装后仍要能识别原始错误，否则上层又不分类了。
func TestHongguoFailureMessageSurvivesWrapping(t *testing.T) {
	downloader := &Downloader{cfg: Config{dataDir: t.TempDir()}, providerHosts: map[string]string{}}
	wrapped := fmt.Errorf("红果该集没有可用线路；网页线路也不可用：%w；%w", errHongguoEmptyBody, errors.New("404"))
	if kind := hongguoMediaFailureKind(wrapped); kind != hongguoFailureEmptyBody {
		t.Fatalf("包装后归类 = %s, want %s", kind, hongguoFailureEmptyBody)
	}
	described := downloader.hongguoDescribeFailure(wrapped)
	if !errors.Is(described, errHongguoEmptyBody) {
		t.Fatal("描述后必须保留错误链")
	}
	if !strings.Contains(described.Error(), hongguoFailureEmptyBody) {
		t.Fatalf("描述里应带类型标记，实际 %q", described.Error())
	}
}

// 熔断剩余的提示要带时长，用户才知道该等多久。
func TestHongguoFailureMessageShowsCooldown(t *testing.T) {
	downloader := &Downloader{cfg: Config{dataDir: t.TempDir()}, providerHosts: map[string]string{}}
	downloader.hongguoMediaCircuitTripNow()
	message := downloader.hongguoMediaFailureMessage(fmt.Errorf("%w：%v", errHongguoMediaCircuitOpen, errHongguoEmptyBody))
	if !strings.Contains(message, "自动重试") {
		t.Fatalf("冷却提示应说明会自动重试，实际 %q", message)
	}
	if !strings.Contains(message, "360p") {
		t.Fatalf("冷却提示应说明已降级到 360p，实际 %q", message)
	}
	if remaining := downloader.hongguoMediaCircuitRemaining(); remaining < 19*time.Minute {
		t.Fatalf("首次熔断应约 20 分钟，实际 %s", remaining)
	}
}
