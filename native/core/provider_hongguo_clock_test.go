package core

import (
	"net/http"
	"testing"
	"time"
)

// 服务器 Date 偏差超过秒级精度才校准；超大偏差不可信，不采信。
func TestHongguoClockCalibratesFromServerDate(t *testing.T) {
	defer hongguoClockOffset.Store(0)
	hongguoClockOffset.Store(0)

	// 偏 1 分钟：应当校准。
	server := time.Now().Add(time.Minute).UTC().Format(http.TimeFormat)
	hongguoAbsorbServerDate(http.Header{"Date": []string{server}})
	got := time.Until(hongguoNow())
	if got < 50*time.Second || got > 70*time.Second {
		t.Fatalf("偏差 1 分钟应被校准，实际 hongguoNow 领先 %s", got)
	}

	// 偏 2 秒（Date 秒级精度内）：不应改动。
	hongguoClockOffset.Store(0)
	server = time.Now().Add(2 * time.Second).UTC().Format(http.TimeFormat)
	hongguoAbsorbServerDate(http.Header{"Date": []string{server}})
	if drift := time.Until(hongguoNow()); drift > hongguoClockTolerance {
		t.Fatalf("偏差 2 秒不应校准，实际领先 %s", drift)
	}

	// 偏 20 分钟：超出可信上限，不应采信。
	hongguoClockOffset.Store(0)
	server = time.Now().Add(20 * time.Minute).UTC().Format(http.TimeFormat)
	hongguoAbsorbServerDate(http.Header{"Date": []string{server}})
	if drift := time.Until(hongguoNow()); drift > hongguoClockTolerance {
		t.Fatalf("偏差 20 分钟不应采信，实际领先 %s", drift)
	}

	// 空 / 非法 Date：不 panic、不改动。
	hongguoAbsorbServerDate(http.Header{})
	hongguoAbsorbServerDate(http.Header{"Date": []string{"not-a-date"}})
}

// medusa 信封版本可经环境变量切换：前缀 3（旧版）↔ 5（新版），非法长度拒绝。
func TestHongguoMedusaBlobOverride(t *testing.T) {
	base := hongguoSignProfileFor("")
	if base.VersionBlob[:8] != "03000000" {
		t.Fatalf("默认档 medusa 前缀应为 03000000，实际 %s", base.VersionBlob[:8])
	}

	newBlob := "05000000f7e85ffad7d7dc3bd62ac87057cf6118"
	t.Setenv("ZGJ_HONGGUO_MEDUSA_BLOB", newBlob)
	applied := applyHongguoSignProfileOverrides(base)
	if applied.VersionBlob != newBlob {
		t.Fatalf("环境变量应覆盖信封版本，实际 %s", applied.VersionBlob)
	}

	t.Setenv("ZGJ_HONGGUO_MEDUSA_BLOB", "05000000aa") // 长度不合法
	if applied := applyHongguoSignProfileOverrides(base); applied.VersionBlob != base.VersionBlob {
		t.Fatalf("非法长度应保持原值，实际 %s", applied.VersionBlob)
	}

	t.Setenv("ZGJ_HONGGUO_MEDUSA_BLOB", "zzzzzzzz")
	if applied := applyHongguoSignProfileOverrides(base); applied.VersionBlob != base.VersionBlob {
		t.Fatalf("非十六进制应保持原值，实际 %s", applied.VersionBlob)
	}
}
