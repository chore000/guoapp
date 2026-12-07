package core

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ---------------------------------------------------------------- 分类 / 目录

// fetchHongtaoCategories 分类表取自 /ht/users/appConfig 的 videoTypeList。
func (d *Downloader) fetchHongtaoCategories(ctx context.Context) ([]nativeCategory, error) {
	hongtaoCategoryCache.Lock()
	cached := hongtaoCategoryCache.entries
	fresh := time.Now().Before(hongtaoCategoryCache.expiresAt)
	hongtaoCategoryCache.Unlock()
	if fresh && len(cached) > 0 {
		return cached, nil
	}
	data, err := d.hongtaoCall(ctx, "/ht/users/appConfig", nil)
	if err != nil {
		if len(cached) > 0 {
			return cached, nil
		}
		return nil, err
	}
	config := duanjuFindMap(data, "appConfig")
	if config == nil {
		config = data
	}
	var categories []nativeCategory
	for _, entry := range duanjuMapList(duanjuFindList(config, "videoTypeList")) {
		id := duanjuFindString(entry, "typeId", "id")
		name := duanjuPlainText(duanjuFindString(entry, "typeName", "name"))
		if id == "" || name == "" {
			continue
		}
		categories = append(categories, nativeCategory{ID: id, Name: name})
	}
	if len(categories) == 0 {
		return nil, errors.New("红桃视频未返回分类信息")
	}
	hongtaoCategoryCache.Lock()
	hongtaoCategoryCache.entries = categories
	hongtaoCategoryCache.expiresAt = time.Now().Add(hongtaoCategoryTTL)
	hongtaoCategoryCache.Unlock()
	return categories, nil
}

// hongtaoCategoryName 解析分类 id 对应的名称；空分类返回空串表示全部分类。
func (d *Downloader) hongtaoCategoryName(ctx context.Context, category string) string {
	category = strings.TrimSpace(category)
	if category == "" {
		return ""
	}
	categories, err := d.fetchHongtaoCategories(ctx)
	if err != nil {
		return ""
	}
	for _, entry := range categories {
		if entry.ID == category {
			return entry.Name
		}
	}
	return ""
}

// fetchHongtaoCatalogPage 目录分页：分类页走 /ht/content/search（keywords=分类名），
// 首页用 /ht/content/home 的推荐位，后续页回落到全库检索流。
func (d *Downloader) fetchHongtaoCatalogPage(ctx context.Context, page int, category string) ([]Drama, bool, error) {
	if page < 1 {
		page = 1
	}
	name := duanjuSourceName(sourceHongtaoVideo)
	keyword := d.hongtaoCategoryName(ctx, category)
	if keyword == "" && strings.TrimSpace(category) != "" {
		// 未知分类：退化为按分类 id 检索，避免直接返回空目录。
		keyword = strings.TrimSpace(category)
	}
	if page == 1 && keyword == "" {
		if items, ok, err := d.hongtaoHomeFeed(ctx); err == nil && len(items) > 0 {
			return items, ok, nil
		}
	}
	data, err := d.hongtaoCall(ctx, "/ht/content/search", map[string]any{
		"keywords": keyword,
		"pageNo":   page,
	})
	if err != nil {
		return nil, false, err
	}
	items := hongtaoDramaList(duanjuFindList(data, "searchList"))
	if len(items) == 0 {
		return nil, false, fmt.Errorf("%s未返回目录内容", name)
	}
	totalPage := duanjuFindInt(data, "totalPage")
	return items, totalPage > page, nil
}

// hongtaoHomeFeed 首页推荐位：取 /ht/content/home 里的真实视频条目。
func (d *Downloader) hongtaoHomeFeed(ctx context.Context) ([]Drama, bool, error) {
	data, err := d.hongtaoCall(ctx, "/ht/content/home", map[string]any{"showId": hongtaoShowID})
	if err != nil {
		return nil, false, err
	}
	var items []Drama
	seen := map[string]bool{}
	for _, entry := range duanjuMapList(duanjuFindList(data, "contentClassifyList")) {
		classifyName := duanjuPlainText(duanjuFindString(entry, "classifyName"))
		// 跳过 Banner、广告位等非视频位（分类名为空的多为轮播与广告）。
		if classifyName == "" {
			continue
		}
		for _, drama := range hongtaoDramaList(entry["contentList"]) {
			if seen[drama.SourceID] {
				continue
			}
			seen[drama.SourceID] = true
			items = append(items, drama)
		}
	}
	if len(items) == 0 {
		return nil, false, errors.New("红桃视频首页没有可展示内容")
	}
	return items, true, nil
}

// searchHongtao 在线搜索：/ht/content/search 的 keywords 参数。
func (d *Downloader) searchHongtao(ctx context.Context, query string) ([]Drama, error) {
	keyword := strings.TrimSpace(query)
	if keyword == "" {
		return nil, errors.New("请输入要搜索的关键词")
	}
	data, err := d.hongtaoCall(ctx, "/ht/content/search", map[string]any{
		"keywords": keyword,
		"pageNo":   1,
	})
	if err != nil {
		return nil, err
	}
	items := hongtaoDramaList(duanjuFindList(data, "searchList"))
	if len(items) == 0 {
		return nil, fmt.Errorf("%s未找到相关内容", duanjuSourceName(sourceHongtaoVideo))
	}
	return items, nil
}
