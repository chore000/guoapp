package core

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// 通用 maccms V10 采集接口（api.php/provide/vod/）。
//
// 与 provider_duanju_maccms.go 的分工：那边是逐站点逆向 HTML 模板，一站一套选择器，
// 站点改版就得重写；这边走标准采集协议，一个实现通吃所有提供 api.php 的资源站，
// 新增站点只要往 duanjuProviderCatalog 里加一条 Kind=maccmsApi 的记录。
//
// 已知坑（实测）：短剧的类型 id 各站不同（量子 46、暴风 58、极速 38），
// 必须按 ac=list 返回的 class 名称现查，不能硬编码；名称含"擦边"的分类一律不取。

const maccmsAPIPath = "api.php/provide/vod/"

// 短剧分类的匹配优先级：完全叫"短剧"最稳，其次名称里带短剧。
const maccmsAPIShortName = "短剧"

var maccmsAPITypeCache sync.Map // source -> []nativeCategory

func isMaccmsAPISource(source string) bool {
	spec, found := duanjuSourceSpecFor(source)
	return found && spec.Kind == "maccmsApi"
}

// maccmsAPIEndpoint 拼出采集接口地址；spec.Base 存的是站点根域。
func (d *Downloader) maccmsAPIEndpoint(source string) (string, error) {
	base := d.duanjuBaseURL(source)
	if base == "" {
		return "", errors.New("站源地址不可用")
	}
	return maccmsAPIEndpointFor(base), nil
}

func maccmsAPIEndpointFor(base string) string {
	base = strings.TrimRight(base, "/")
	if strings.Contains(base, "/api.php") {
		return base
	}
	return base + "/" + maccmsAPIPath
}

// maccmsAPIGet 依次尝试主域与镜像，首个成功即返回；全部失败才把最后一个错误抛出。
func (d *Downloader) maccmsAPIGet(ctx context.Context, source string, query url.Values) (map[string]any, error) {
	bases := d.duanjuBaseURLCandidates(source)
	if len(bases) == 0 {
		return nil, errors.New("站源地址不可用")
	}
	var lastErr error
	for _, base := range bases {
		endpoint := maccmsAPIEndpointFor(base)
		address := endpoint
		if encoded := query.Encode(); encoded != "" {
			address += "?" + encoded
		}
		result, err := d.duanjuJSON(ctx, duanjuRequest{Source: source, Address: address, Referer: endpoint})
		if err != nil {
			lastErr = err
			if ctx.Err() != nil {
				return nil, err
			}
			continue
		}
		if code := duanjuFindString(result, "code"); code != "" && code != "1" {
			message := duanjuFindString(result, "msg")
			if message == "" {
				message = "code " + code
			}
			lastErr = fmt.Errorf("%s采集接口拒绝请求（%s）", duanjuSourceName(source), truncate(message, 40))
			continue
		}
		return result, nil
	}
	return nil, lastErr
}

// maccmsAPIShortCategories 现查该站的短剧分类，按名称匹配，结果按进程缓存。
func (d *Downloader) maccmsAPIShortCategories(ctx context.Context, source string, force bool) ([]nativeCategory, error) {
	source = canonicalProviderSource(source)
	if !force {
		if cached, found := maccmsAPITypeCache.Load(source); found {
			if items, ok := cached.([]nativeCategory); ok && len(items) > 0 {
				return items, nil
			}
		}
	}
	result, err := d.maccmsAPIGet(ctx, source, url.Values{"ac": {"list"}})
	if err != nil {
		return nil, err
	}
	classes, _ := result["class"].([]any)
	type scored struct {
		category nativeCategory
		weight   int
	}
	candidates := make([]scored, 0, len(classes))
	for _, entry := range classes {
		row, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		name := strings.TrimSpace(duanjuFindString(row, "type_name", "typeName"))
		id := duanjuFindString(row, "type_id", "typeId")
		if name == "" || id == "" {
			continue
		}
		// 擦边类内容不纳入。
		if strings.Contains(name, "擦边") {
			continue
		}
		weight := 0
		switch {
		case name == maccmsAPIShortName:
			weight = 3
		case strings.Contains(name, maccmsAPIShortName):
			weight = 2
		case strings.Contains(name, "微短剧"):
			weight = 1
		}
		if weight == 0 {
			continue
		}
		candidates = append(candidates, scored{category: nativeCategory{ID: id, Name: name}, weight: weight})
	}
	if len(candidates) == 0 {
		return nil, fmt.Errorf("%s未提供短剧分类", duanjuSourceName(source))
	}
	sort.SliceStable(candidates, func(left, right int) bool {
		if candidates[left].weight != candidates[right].weight {
			return candidates[left].weight > candidates[right].weight
		}
		return candidates[left].category.ID < candidates[right].category.ID
	})
	items := make([]nativeCategory, 0, len(candidates))
	for _, entry := range candidates {
		items = append(items, entry.category)
	}
	maccmsAPITypeCache.Store(source, items)
	return items, nil
}

func (d *Downloader) fetchMaccmsAPICategories(ctx context.Context, source string) ([]nativeCategory, error) {
	return d.maccmsAPIShortCategories(ctx, source, false)
}

// fetchMaccmsAPICatalogPage 拉一页目录。category 是短剧类型 id，空则用首个短剧分类。
func (d *Downloader) fetchMaccmsAPICatalogPage(ctx context.Context, source string, page int, category string) ([]Drama, bool, error) {
	source = canonicalProviderSource(source)
	typeID := strings.TrimSpace(category)
	if typeID == "" {
		items, err := d.maccmsAPIShortCategories(ctx, source, false)
		if err != nil {
			return nil, false, err
		}
		typeID = items[0].ID
	}
	if !webProviderNumericID.MatchString(typeID) {
		return nil, false, errors.New("内容分类无效")
	}
	result, err := d.maccmsAPIGet(ctx, source, url.Values{
		"ac": {"detail"},
		"t":  {typeID},
		"pg": {strconv.Itoa(max(1, page))},
	})
	if err != nil {
		return nil, false, err
	}
	rows, _ := result["list"].([]any)
	items := make([]Drama, 0, len(rows))
	seen := map[string]bool{}
	for _, entry := range rows {
		row, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		drama, valid := maccmsAPIDrama(row, source)
		if !valid || seen[drama.SourceID] {
			continue
		}
		seen[drama.SourceID] = true
		items = append(items, drama)
	}
	if len(items) == 0 {
		return nil, false, fmt.Errorf("%s没有返回短剧内容", duanjuSourceName(source))
	}
	totalPages := duanjuFindInt(result, "pagecount", "page_count")
	hasMore := totalPages > 0 && page < totalPages
	return items, hasMore, nil
}

func (d *Downloader) fetchMaccmsAPIDetail(ctx context.Context, source, sourceID string) (Drama, []Chapter, error) {
	source = canonicalProviderSource(source)
	if !webProviderNumericID.MatchString(sourceID) {
		return Drama{}, nil, errors.New("剧集编号无效")
	}
	result, err := d.maccmsAPIGet(ctx, source, url.Values{"ac": {"detail"}, "ids": {sourceID}})
	if err != nil {
		return Drama{}, nil, err
	}
	rows, _ := result["list"].([]any)
	if len(rows) == 0 {
		return Drama{}, nil, fmt.Errorf("%s未找到该剧", duanjuSourceName(source))
	}
	row, ok := rows[0].(map[string]any)
	if !ok {
		return Drama{}, nil, errors.New("站源返回的数据格式无法识别")
	}
	drama, valid := maccmsAPIDrama(row, source)
	if !valid {
		return Drama{}, nil, fmt.Errorf("%s未返回有效剧集信息", duanjuSourceName(source))
	}
	episodes := maccmsAPIEpisodes(row)
	if len(episodes) == 0 {
		return drama, nil, fmt.Errorf("%s未返回可播放分集", duanjuSourceName(source))
	}
	endpoint, _ := d.maccmsAPIEndpoint(source)
	chapters := make([]Chapter, 0, len(episodes))
	for _, episode := range episodes {
		chapters = append(chapters, duanjuChapter(source, sourceID, episode.Index, episode.Title, episode.URL, "", endpoint))
	}
	sortDuanjuChapters(chapters)
	return drama, chapters, nil
}

func (d *Downloader) searchMaccmsAPI(ctx context.Context, source, query string) ([]Drama, error) {
	source = canonicalProviderSource(source)
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, nil
	}
	result, err := d.maccmsAPIGet(ctx, source, url.Values{"ac": {"detail"}, "wd": {query}})
	if err != nil {
		return nil, err
	}
	rows, _ := result["list"].([]any)
	items := make([]Drama, 0, len(rows))
	seen := map[string]bool{}
	for _, entry := range rows {
		row, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		drama, valid := maccmsAPIDrama(row, source)
		if !valid || seen[drama.SourceID] {
			continue
		}
		seen[drama.SourceID] = true
		items = append(items, drama)
	}
	return items, nil
}

func maccmsAPIDrama(row map[string]any, source string) (Drama, bool) {
	sourceID := duanjuFindString(row, "vod_id", "id")
	title := strings.TrimSpace(duanjuFindString(row, "vod_name", "name"))
	if !webProviderNumericID.MatchString(sourceID) || title == "" {
		return Drama{}, false
	}
	remark := strings.TrimSpace(duanjuFindString(row, "vod_remarks"))
	drama := Drama{
		ID:           providerDramaID(source, sourceID),
		Source:       source,
		SourceID:     sourceID,
		Title:        title,
		Name:         title,
		Cover:        duanjuFindString(row, "vod_pic", "vod_pic_thumb"),
		Remark:       remark,
		ChannelName:  duanjuSourceName(source),
		CategoryName: duanjuFindString(row, "type_name"),
		Score:        duanjuFindString(row, "vod_douban_score", "vod_score"),
		OnlineDate:   duanjuFindString(row, "vod_pubdate", "vod_year"),
	}
	if count := duanjuEpisodeNumber(remark, 0); count > 0 {
		drama.EpisodeCount = strconv.Itoa(count)
	}
	if intro := duanjuPlainText(duanjuFindString(row, "vod_content", "vod_blurb")); intro != "" {
		drama.Intro, drama.Desc = truncate(intro, 600), truncate(intro, 200)
	}
	if tags := strings.TrimSpace(duanjuFindString(row, "vod_class")); tags != "" {
		for _, tag := range strings.Split(tags, ",") {
			if value := strings.TrimSpace(tag); value != "" {
				drama.Tags = append(drama.Tags, value)
			}
		}
	}
	if strings.Contains(remark, "完结") {
		drama.ReleaseStatus = "finished"
	}
	return drama, true
}

// maccmsAPIEpisodes 从 vod_play_from / vod_play_url 里挑最合适的线路。
// 两者都用 $$$ 分隔多线路，线路内用 # 分隔分集、用 $ 分隔"名称+地址"。
func maccmsAPIEpisodes(row map[string]any) []providerEpisode {
	playURL := strings.TrimSpace(duanjuFindString(row, "vod_play_url"))
	if playURL == "" {
		return nil
	}
	sources := strings.Split(playURL, "$$$")
	bestIndex, bestWeight := -1, -1
	for index, item := range sources {
		weight := maccmsAPIPlayWeight(item)
		if weight > bestWeight {
			bestIndex, bestWeight = index, weight
		}
	}
	if bestIndex < 0 {
		return nil
	}
	episodes := make([]providerEpisode, 0, 32)
	for _, entry := range strings.Split(sources[bestIndex], "#") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		title, address := entry, ""
		if name, link, found := strings.Cut(entry, "$"); found {
			title, address = strings.TrimSpace(name), strings.TrimSpace(link)
		} else {
			address = entry
		}
		if !isProviderHTTPMediaURL(address) {
			continue
		}
		episodes = append(episodes, providerEpisode{
			Title: title,
			URL:   address,
			Index: len(episodes) + 1,
		})
	}
	return episodes
}

// maccmsAPIPlayWeight 给线路打分：能直连播放的 m3u8 最优，其次是 mp4。
func maccmsAPIPlayWeight(source string) int {
	first := source
	if head, _, found := strings.Cut(source, "#"); found {
		first = head
	}
	if _, link, found := strings.Cut(first, "$"); found {
		first = link
	}
	lower := strings.ToLower(first)
	switch {
	case strings.Contains(lower, ".m3u8"):
		return 3
	case strings.Contains(lower, ".mp4"):
		return 2
	case isProviderHTTPMediaURL(strings.TrimSpace(first)):
		return 1
	}
	return 0
}
