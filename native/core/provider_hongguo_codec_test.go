package core

import (
	"testing"
)

// 全站只有 bytevc2（H.266）时应返回可转码的媒体，而不是直接失败。
func TestHongguoBytevc2OnlyMarksTranscode(t *testing.T) {
	model := map[string]any{"video_list": []any{
		map[string]any{"main_url": "https://media.test/a.mp4", "video_meta": map[string]any{"codec_type": "bytevc2", "definition": "1080p", "vheight": "1080"}},
		map[string]any{"main_url": "https://media.test/b.mp4", "video_meta": map[string]any{"codec_type": "bytevc2", "definition": "720p", "vheight": "720"}},
	}}
	media, err := selectHongguoAppMedia(model)
	if err != nil {
		t.Fatalf("全 bytevc2 应返回可转码媒体: %v", err)
	}
	if !media.Transcode {
		t.Fatal("全 bytevc2 媒体必须标记 Transcode")
	}
	if media.Quality != 1080 {
		t.Fatalf("清晰度 = %d, want 1080", media.Quality)
	}
	if hongguoRiskFailure(err) {
		t.Fatal("编码不支持不能被当成网关风控")
	}
}

// 混有兼容编码时仍应优先选兼容项，不受 bytevc2 影响。
func TestHongguoBytevc2MixedPicksCompatible(t *testing.T) {
	model := map[string]any{"video_list": []any{
		map[string]any{"main_url": "https://media.test/a.mp4", "video_meta": map[string]any{"codec_type": "bytevc2", "definition": "2160p"}},
		map[string]any{"main_url": "https://media.test/b.mp4", "video_meta": map[string]any{"codec_type": "h264", "definition": "720p", "vheight": "720"}},
	}}
	media, err := selectHongguoAppMedia(model)
	if err != nil {
		t.Fatalf("应选中兼容编码: %v", err)
	}
	if media.Quality != 720 {
		t.Fatalf("清晰度 = %d, want 720", media.Quality)
	}
	if media.Transcode {
		t.Fatal("存在兼容编码时不应触发转码")
	}
}
