package core

import "testing"

func TestNormalizeCoverHost(t *testing.T) {
	cases := map[string]string{
		// 红果签名域名：换到公开域名，路径和 tplv 参数保持不变。
		"https://p3-reading-sign.fqnovelpic.com/novel-pic/abc~tplv-x.image": "https://p6-novel.byteimg.com/novel-pic/abc~tplv-x.image",
		"https://p9-reading-sign.fqnovelpic.com/novel-pic/def~tplv-y.image": "https://p6-novel.byteimg.com/novel-pic/def~tplv-y.image",
		// 带签名参数的：换域名并去掉签名（否则 CDN 会返回 HEIC 原图）。
		"https://p3-reading-sign.fqnovelpic.com/novel-pic/abc~tplv-x.image?signature=XYZ%2F1": "https://p6-novel.byteimg.com/novel-pic/abc~tplv-x.image",
		// 本来就正常的域名不动。
		"https://p6-novel.byteimg.com/novel-pic/abc.image": "https://p6-novel.byteimg.com/novel-pic/abc.image",
		// 其它源不动。
		"https://video.huangju.net/posters/yanyu/drama-1.jpg": "https://video.huangju.net/posters/yanyu/drama-1.jpg",
		// 无效输入原样返回。
		"":          "",
		"not a url": "not a url",
	}
	for input, want := range cases {
		if got := normalizeCoverHost(input); got != want {
			t.Errorf("normalizeCoverHost(%q) = %q, want %q", input, got, want)
		}
	}
}
