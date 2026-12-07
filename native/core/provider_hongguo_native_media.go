package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

// errHongguoCodecUnsupported 表示该集只提供 H.266（bytevc2）编码。
// 这不是风控、也不是权限问题：当前播放内核（ffmpeg / libmpv）没有 VVC 解码器。
// 单独区分出来，避免它被拼进「被网关拦截」的提示里误导判断。
var errHongguoCodecUnsupported = errors.New("该集仅提供 H.266（bytevc2）编码，当前播放内核不支持；建议切换到其他站源观看")

func (downloader *Downloader) resolveHongguoAppMedia(ctx context.Context, seriesID, videoID string) (providerMedia, error) {
	if !hongguoNumericID.MatchString(videoID) {
		return providerMedia{}, errors.New("红果视频 ID 无效")
	}
	// 站点现已校验 App 签名，优先走带完整签名的 multi_video_model 接口。
	// 该接口支持一次请求多集，命中同剧相邻集时合并成一次批量拉取并写缓存。
	if media, err := downloader.resolveHongguoSignedMediaForEpisode(ctx, seriesID, videoID); err == nil {
		return media, nil
	} else if errors.Is(err, errHongguoMediaCircuitOpen) {
		// 熔断期连旧接口一起跳过：它同样被网关拦，多发一次只是白白加重风控。
		return providerMedia{}, err
	}
	// 旧接口保留兜底：部分环境下签名通道不可用时仍可退到原有实现。
	payload := map[string]any{
		"video_id": videoID, "content_type": 1,
		"biz_param": map[string]any{"need_all_video_definition": true, "video_platform": 3},
	}
	result, err := downloader.hongguoAppRequest(ctx, http.MethodPost, "/novel/player/video_model/v1/", nil, payload)
	if err != nil {
		return providerMedia{}, err
	}
	data := nestedMap(result, "data")
	model, _ := data["video_model"].(map[string]any)
	if encoded, ok := data["video_model"].(string); ok {
		decoder := json.NewDecoder(strings.NewReader(encoded))
		decoder.UseNumber()
		if err := decoder.Decode(&model); err != nil {
			return providerMedia{}, errors.New("红果 App 播放信息格式异常")
		}
	}
	return selectHongguoAppMedia(model)
}

func selectHongguoAppMedia(model map[string]any) (providerMedia, error) {
	variants := anyList(model["video_list"])
	if rows, ok := model["video_list"].(map[string]any); ok && len(variants) == 0 {
		keys := make([]string, 0, len(rows))
		for key := range rows {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			variants = append(variants, rows[key])
		}
	}
	duration, _ := strconv.ParseFloat(mapString(model, "video_duration", "duration"), 64)
	var keyErr error
	// 统计编码构成：全站只有 bytevc2 时要给出明确原因，而不是笼统的「无兼容媒体」。
	sawBytevc2, sawCompatible := false, false
	type scoredMedia struct {
		media providerMedia
		score int
	}
	var choices []scoredMedia
	// ByteVC2 保留为候选：内置内核解不了，但可以下载后用带 bvc2 解码器的 ffmpeg 转码。
	var transcodeChoices []scoredMedia
	for _, row := range variants {
		variant, _ := row.(map[string]any)
		meta := nestedMap(variant, "video_meta")
		codec := strings.ToLower(mapString(meta, "codec_type"))
		isBytevc2 := codec == "bytevc2" || strings.Contains(strings.ToLower(mapString(variant, "gear_des_key")), "bytevc2")
		if isBytevc2 {
			sawBytevc2 = true
		} else {
			sawCompatible = true
		}
		addresses := hongguoMediaAddresses(variant)
		if len(addresses) == 0 {
			continue
		}
		media := providerMedia{
			Referer:   "https://novel.snssdk.com/",
			Duration:  time.Duration(duration * float64(time.Second)),
			Transcode: isBytevc2,
		}
		encryption := nestedMap(variant, "encrypt_info")
		spade := mapString(encryption, "spade_a")
		if spade != "" || encryption["encrypt"] == true || mapString(encryption, "encryption_method") == "cenc-aes-ctr" {
			var err error
			media.CENCKey, err = hongguoContentKey(spade)
			if err != nil {
				keyErr = err
				continue
			}
		}
		height, _ := strconv.Atoi(mapString(meta, "vheight"))
		if definition, err := strconv.Atoi(hongguoQualityNumber.FindString(mapString(meta, "definition"))); err == nil && definition > 0 {
			height = definition
		} else if width, _ := strconv.Atoi(mapString(meta, "vwidth")); width > 0 && (height == 0 || width < height) {
			height = width
		}
		media.Quality = height
		quality := height * 10
		if codec == "h264" || codec == "avc1" {
			quality++
		}
		for _, address := range addresses {
			media.URL = address
			if isBytevc2 {
				transcodeChoices = append(transcodeChoices, scoredMedia{media: media, score: quality})
			} else {
				choices = append(choices, scoredMedia{media: media, score: quality})
			}
		}
	}
	if len(choices) > 0 {
		sort.SliceStable(choices, func(i, j int) bool { return choices[i].score > choices[j].score })
		selected := choices[0].media
		for _, choice := range choices {
			selected.Variants = append(selected.Variants, choice.media)
		}
		return selected, nil
	}
	// 全站只有 ByteVC2：交给上层下载转码，播放器最终拿到的是 H.264。
	if len(transcodeChoices) > 0 {
		sort.SliceStable(transcodeChoices, func(i, j int) bool { return transcodeChoices[i].score > transcodeChoices[j].score })
		selected := transcodeChoices[0].media
		selected.Variants = nil
		return selected, nil
	}
	if keyErr != nil {
		return providerMedia{}, fmt.Errorf("红果 App 媒体密钥不可用: %w", keyErr)
	}
	if sawBytevc2 && !sawCompatible {
		return providerMedia{}, errHongguoCodecUnsupported
	}
	return providerMedia{}, errors.New("红果 App 未返回兼容的媒体，已跳过不支持的编码")
}

func hongguoMediaAddresses(info map[string]any) []string {
	var addresses []string
	seen := map[string]bool{}
	var add func(any)
	add = func(value any) {
		switch value := value.(type) {
		case string:
			address := strings.TrimSpace(value)
			if len(address) > 8192 {
				return
			}
			if !isProviderHTTPMediaURL(address) {
				decoded, err := decodeHongguoBase64(address)
				if err != nil {
					return
				}
				address = strings.TrimSpace(string(decoded))
			}
			if isProviderHTTPMediaURL(address) && !seen[address] {
				seen[address] = true
				addresses = append(addresses, address)
			}
		case []any:
			for _, item := range value {
				add(item)
			}
		}
	}
	for _, key := range []string{"main_url", "backup_url", "backup_url_1", "backup_url_2", "backup_urls", "url_list"} {
		add(info[key])
	}
	return addresses
}
