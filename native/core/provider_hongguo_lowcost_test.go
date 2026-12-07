package core

import (
	"encoding/json"
	"testing"
)

// 默认配置只改一处：device_level=4；dr_scene / preload 主路 / gzip 默认全关。
func TestHongguoLowCostDefaults(t *testing.T) {
	t.Setenv("ZGJ_HONGGUO_DEVICE_LEVEL", "")
	t.Setenv("ZGJ_HONGGUO_DR_SCENE", "")
	t.Setenv("ZGJ_HONGGUO_MEDIA_PATH", "")
	t.Setenv("ZGJ_HONGGUO_GZIP", "")

	opts := hongguoLowCostFromEnv()
	if opts.deviceLevel != 4 || opts.drScene != "" || opts.preferPreload || opts.gzipAll {
		t.Fatalf("默认配置不符: %+v", opts)
	}

	payload, err := hongguoVideoModelBatchPayload([]string{"v1"})
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(payload, &decoded); err != nil {
		t.Fatal(err)
	}
	biz := decoded["biz_param"].(map[string]any)
	if level := biz["device_level"]; level != float64(4) {
		t.Fatalf("device_level=%v, want 4", level)
	}
	if _, ok := decoded["dr_scene"]; ok {
		t.Fatal("默认不应带 dr_scene")
	}
}

// 每个开关独立生效，互不影响；device_level 可回退到 3。
func TestHongguoLowCostOverrides(t *testing.T) {
	cases := []struct {
		name      string
		env       map[string]string
		level     int
		drScene   string
		preferPre bool
		gzipAll   bool
	}{
		{"回退旧档 device_level", map[string]string{"ZGJ_HONGGUO_DEVICE_LEVEL": "3"}, 3, "", false, false},
		{"加 dr_scene", map[string]string{"ZGJ_HONGGUO_DR_SCENE": "preload"}, 4, "preload", false, false},
		{"preload 主路", map[string]string{"ZGJ_HONGGUO_MEDIA_PATH": "preload"}, 4, "", true, false},
		{"全路径 gzip", map[string]string{"ZGJ_HONGGUO_GZIP": "1"}, 4, "", false, true},
		{"none 等价于关闭", map[string]string{"ZGJ_HONGGUO_DR_SCENE": "none"}, 4, "", false, false},
		{"非法 device_level 忽略", map[string]string{"ZGJ_HONGGUO_DEVICE_LEVEL": "abc"}, 4, "", false, false},
	}
	for _, item := range cases {
		t.Run(item.name, func(t *testing.T) {
			for _, key := range []string{"ZGJ_HONGGUO_DEVICE_LEVEL", "ZGJ_HONGGUO_DR_SCENE", "ZGJ_HONGGUO_MEDIA_PATH", "ZGJ_HONGGUO_GZIP"} {
				t.Setenv(key, "")
			}
			for key, value := range item.env {
				t.Setenv(key, value)
			}
			opts := hongguoLowCostFromEnv()
			if opts.deviceLevel != item.level || opts.drScene != item.drScene ||
				opts.preferPreload != item.preferPre || opts.gzipAll != item.gzipAll {
				t.Fatalf("得到 %+v, want level=%d scene=%q preload=%v gzip=%v",
					opts, item.level, item.drScene, item.preferPre, item.gzipAll)
			}
		})
	}
}

// dr_scene 开关打开时确实写进 body 顶层（抓包里就是这个位置）。
func TestHongguoLowCostDrSceneInPayload(t *testing.T) {
	t.Setenv("ZGJ_HONGGUO_DR_SCENE", "preload")
	payload, err := hongguoVideoModelBatchPayload([]string{"v1"})
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(payload, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["dr_scene"] != "preload" {
		t.Fatalf("dr_scene=%v, want preload", decoded["dr_scene"])
	}
}
