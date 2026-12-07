package core

import (
	"context"
	"fmt"
	"strings"
)

// ---------------------------------------------------------------- 详情 / 播放

// fetchHongtaoDetail 详情：/ht/content/detail 返回单条视频的播放地址与付费信息。
func (d *Downloader) fetchHongtaoDetail(ctx context.Context, sourceID string) (Drama, []Chapter, error) {
	name := duanjuSourceName(sourceHongtaoVideo)
	data, err := d.hongtaoCall(ctx, "/ht/content/detail", map[string]any{"contentId": sourceID})
	if err != nil {
		return Drama{}, nil, err
	}
	drama := hongtaoDetailDrama(data, sourceID)
	playURL := strings.TrimSpace(duanjuFindString(data, "playUrl", "videoUrl", "url"))

	if playURL == "" {
		return drama, nil, fmt.Errorf("%s未返回播放地址，可能需要解锁后重试", name)
	}
	chapter := duanjuChapter(sourceHongtaoVideo, sourceID, 1, drama.Title, playURL, "", "")
	chapter.VIP = drama.UnlockType != 0
	chapter.BuyPrice = drama.BuyPrice
	chapter.UnlockType = drama.UnlockType
	chapter.TryPlaySeconds = drama.TryPlaySeconds
	return drama, []Chapter{chapter}, nil
}

// resolveHongtaoMedia 播放解析：直连 m3u8（列表内 AES-128 分片加密由播放器处理）。
func (d *Downloader) resolveHongtaoMedia(ctx context.Context, task Task) (providerMedia, error) {
	name := duanjuSourceName(sourceHongtaoVideo)
	address := strings.TrimSpace(task.Chapter.VideoURL)
	if !isProviderHTTPMediaURL(address) {
		// 播放地址带签名且会过期，失效时回到详情接口重新取一次。
		if source, sourceID, valid := splitProviderDramaID(task.DramaID); valid && canonicalProviderSource(source) == sourceHongtaoVideo {
			_, chapters, err := d.fetchHongtaoDetail(ctx, sourceID)
			if err != nil {
				return providerMedia{}, err
			}
			for _, chapter := range chapters {
				if chapter.ID == task.Chapter.ID || len(chapters) == 1 {
					address = chapter.VideoURL
					break
				}
			}
		}
	}
	if !isProviderHTTPMediaURL(address) {
		return providerMedia{}, fmt.Errorf("%s未返回有效播放地址，请刷新详情后重试", name)
	}
	return d.prepareWebProviderMedia(ctx, providerMedia{URL: address}, name)
}

// hongtaoGuessList 相关推荐：/ht/content/guessContent。
func (d *Downloader) hongtaoGuessList(ctx context.Context, sourceID string) ([]Drama, error) {
	data, err := d.hongtaoCall(ctx, "/ht/content/guessContent", map[string]any{"contentId": sourceID})
	if err != nil {
		return nil, err
	}
	return hongtaoDramaList(duanjuFindList(data, "guessLikeContentList")), nil
}

// hongtaoRankList 排行榜：/ht/content/queryRankList。
func (d *Downloader) hongtaoRankList(ctx context.Context, rankType string) ([]Drama, error) {
	extra := map[string]any{}
	if rankType = strings.TrimSpace(rankType); rankType != "" {
		extra["rankType"] = rankType
	}
	data, err := d.hongtaoCall(ctx, "/ht/content/queryRankList", extra)
	if err != nil {
		return nil, err
	}
	var items []Drama
	for _, entry := range duanjuMapList(duanjuFindList(data, "rankDetailList")) {
		items = append(items, hongtaoDramaList(entry["contentList"])...)
	}
	return items, nil
}

// hongtaoRankBoards 排行榜板块：/ht/content/queryRankList 的 cfgRankList。
func (d *Downloader) hongtaoRankBoards(ctx context.Context) ([]nativeCategory, error) {
	data, err := d.hongtaoCall(ctx, "/ht/content/queryRankList", nil)
	if err != nil {
		return nil, err
	}
	var boards []nativeCategory
	for _, entry := range duanjuMapList(duanjuFindList(data, "cfgRankList")) {
		id := duanjuFindString(entry, "rankType", "id")
		name := duanjuPlainText(duanjuFindString(entry, "rankName", "name"))
		if id == "" || name == "" {
			continue
		}
		boards = append(boards, nativeCategory{ID: id, Name: name})
	}
	return boards, nil
}
