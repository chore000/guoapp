package core

import (
	"encoding/json"
	"strconv"
	"strings"
)

// ---------------------------------------------------------------- 数据映射

// hongtaoTags 解析逗号分隔的内容标签。
func hongtaoTags(node map[string]any) []string {
	raw := duanjuFindString(node, "tags", "tag")
	if raw == "" {
		return nil
	}
	seen := map[string]bool{}
	var tags []string
	for _, entry := range strings.Split(raw, ",") {
		tag := strings.TrimSpace(duanjuPlainText(entry))
		if tag == "" || seen[tag] {
			continue
		}
		seen[tag] = true
		tags = append(tags, tag)
	}
	return tags
}

func hongtaoFloat(node map[string]any, keys ...string) float64 {
	for _, key := range keys {
		value, found := node[key]
		if !found {
			continue
		}
		switch typed := value.(type) {
		case float64:
			return typed
		case json.Number:
			if number, err := typed.Float64(); err == nil {
				return number
			}
		case string:
			if number, err := strconv.ParseFloat(strings.TrimSpace(typed), 64); err == nil {
				return number
			}
		}
	}
	return 0
}

func hongtaoCover(node map[string]any) string {
	return duanjuCover("", node, "img", "cover", "coverImg", "poster", "image", "pic")
}

// hongtaoDramaFromNode 把一条 content 记录映射成 Drama。
func hongtaoDramaFromNode(node map[string]any) Drama {
	id := duanjuFindString(node, "contentId", "id")
	if id == "" {
		return Drama{}
	}
	tags := hongtaoTags(node)
	title := duanjuPlainText(duanjuFindString(node, "title", "name"))
	drama := Drama{
		ID:             providerDramaID(sourceHongtaoVideo, id),
		Source:         sourceHongtaoVideo,
		SourceID:       id,
		Title:          title,
		Name:           title,
		Intro:          duanjuPlainText(duanjuFindString(node, "description", "desc", "remark")),
		Cover:          hongtaoCover(node),
		EpisodeCount:   json.Number("1"),
		Category:       duanjuCSV(tags),
		Tags:           tags,
		ChannelName:    duanjuSourceName(sourceHongtaoVideo),
		Score:          duanjuFindString(node, "score"),
		Views:          duanjuFindString(node, "viewQty"),
		Heat:           duanjuFindString(node, "likeNum"),
		OnlineDate:     duanjuFindString(node, "onlineTime"),
		Duration:       duanjuFindString(node, "duration"),
		BuyPrice:       hongtaoFloat(node, "buyPrice"),
		UnlockType:     duanjuFindInt(node, "unlockType"),
		TryPlaySeconds: duanjuFindInt(node, "tryPlaySeconds"),
	}
	if drama.Title == "" {
		drama.Title = "红桃视频 " + id
	}
	// unlockType 非 0 表示需要解锁购买，按站点的 VIP 语义标记。
	if drama.UnlockType != 0 {
		vip := true
		drama.VIP = &vip
	}
	return drama
}

// hongtaoIsAd 判断是否广告位：contentType=3 为轮播与广告位，
// 它们的 contentId 在详情接口会返回「内容不存在」，不能进入目录。
func hongtaoIsAd(node map[string]any) bool {
	return duanjuFindInt(node, "contentType") == 3
}

// hongtaoDramaList 把 content 列表映射成 Drama 列表（跳过广告位）。
func hongtaoDramaList(value any) []Drama {
	rows, ok := value.([]any)
	if !ok {
		return nil
	}
	items := make([]Drama, 0, len(rows))
	for _, entry := range rows {
		node, ok := entry.(map[string]any)
		if !ok || hongtaoIsAd(node) {
			continue
		}
		if drama := hongtaoDramaFromNode(node); drama.ID != "" {
			items = append(items, drama)
		}
	}
	return items
}

// hongtaoDetailDrama 由详情响应构造 Drama：详情只下发播放与付费字段，
// 标题、封面等由目录条目合并补全。
func hongtaoDetailDrama(node map[string]any, sourceID string) Drama {
	tags := hongtaoTags(node)
	drama := Drama{
		ID:             providerDramaID(sourceHongtaoVideo, sourceID),
		Source:         sourceHongtaoVideo,
		SourceID:       sourceID,
		Tags:           tags,
		Category:       duanjuCSV(tags),
		ChannelName:    duanjuSourceName(sourceHongtaoVideo),
		Score:          duanjuFindString(node, "score"),
		Heat:           duanjuFindString(node, "likeNum"),
		OnlineDate:     duanjuFindString(node, "onlineTime"),
		BuyPrice:       hongtaoFloat(node, "buyPrice"),
		UnlockType:     duanjuFindInt(node, "unlockType"),
		TryPlaySeconds: duanjuFindInt(node, "tryPlaySeconds"),
	}
	if drama.UnlockType != 0 {
		vip := true
		drama.VIP = &vip
	}
	return drama
}

