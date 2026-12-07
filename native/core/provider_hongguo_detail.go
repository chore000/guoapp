package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"time"
)

type hongguoDetailEntry struct {
	Drama    Drama
	Chapters []Chapter
	// VideoTypes 记录每个分集自己的 content_type（短剧 1004、合集分集 1003）。
	// 批量取流接口按 content_type 分桶，用错类型服务端会查不到实体、直接回空包。
	VideoTypes map[string]string
	ExpiresAt  time.Time
}

type hongguoDetailCall struct {
	done  chan struct{}
	entry hongguoDetailEntry
	err   error
}

func (downloader *Downloader) hongguoAppDetail(ctx context.Context, seriesID string) (hongguoDetailEntry, error) {
	if !hongguoNumericID.MatchString(seriesID) {
		return hongguoDetailEntry{}, errors.New("红果剧集 ID 无效")
	}
	client := downloader.hongguoClient()
	client.mu.Lock()
	if cached, found := client.details[seriesID]; found && time.Now().Before(cached.ExpiresAt) {
		client.mu.Unlock()
		return cached, nil
	}
	if pending := client.pending[seriesID]; pending != nil {
		client.mu.Unlock()
		select {
		case <-ctx.Done():
			return hongguoDetailEntry{}, ctx.Err()
		case <-pending.done:
			if (errors.Is(pending.err, context.Canceled) || errors.Is(pending.err, context.DeadlineExceeded)) && ctx.Err() == nil {
				return downloader.hongguoAppDetail(ctx, seriesID)
			}
			return pending.entry, pending.err
		}
	}
	pending := &hongguoDetailCall{done: make(chan struct{})}
	client.pending[seriesID] = pending
	client.mu.Unlock()
	// 旧签名通道（version_code 73532）已被服务端拒绝，详情必须走 App 完整签名通道。
	payload, marshalErr := json.Marshal(map[string]any{"series_id": seriesID})
	var result map[string]any
	err := marshalErr
	if err == nil {
		result, err = downloader.hongguoAppSignedPost(ctx, "/novel/player/video_detail/v1/", payload)
	}
	var entry hongguoDetailEntry
	if err == nil {
		entry, err = parseHongguoAppDetail(result, seriesID)
	}
	client.mu.Lock()
	if err == nil {
		if len(client.details) >= hongguoDetailCacheLimit {
			pruneHongguoDetailCache(client, time.Now())
		}
		entry.ExpiresAt = time.Now().Add(5 * time.Minute)
		client.details[seriesID] = entry
	}
	pending.entry, pending.err = entry, err
	delete(client.pending, seriesID)
	close(pending.done)
	client.mu.Unlock()
	return entry, err
}

// hongguoCachedDetail 只读详情缓存，不发起请求。
// 后台预热、健康检测这类「顺手做的事」用它，避免为了不紧急的目的消耗取流额度。
func (downloader *Downloader) hongguoCachedDetail(seriesID string) (hongguoDetailEntry, bool) {
	if !hongguoNumericID.MatchString(seriesID) {
		return hongguoDetailEntry{}, false
	}
	client := downloader.hongguoClient()
	client.mu.Lock()
	defer client.mu.Unlock()
	cached, found := client.details[seriesID]
	if !found || !time.Now().Before(cached.ExpiresAt) {
		return hongguoDetailEntry{}, false
	}
	return cached, true
}

// 详情缓存满了不再整体清空：批量补资料时会反复请求同一批剧，
// 改为一并淘汰过期与最旧的四分之一，保住刚取到的热数据。
const hongguoDetailCacheLimit = 128

func pruneHongguoDetailCache(client *hongguoAppClient, now time.Time) {
	for id, entry := range client.details {
		if !entry.ExpiresAt.IsZero() && now.After(entry.ExpiresAt) {
			delete(client.details, id)
		}
	}
	if len(client.details) < hongguoDetailCacheLimit {
		return
	}
	type detailEntry struct {
		id string
		at time.Time
	}
	entries := make([]detailEntry, 0, len(client.details))
	for id, entry := range client.details {
		entries = append(entries, detailEntry{id: id, at: entry.ExpiresAt})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].at.Before(entries[j].at) })
	for index := 0; index < len(entries)/4; index++ {
		delete(client.details, entries[index].id)
	}
}

func parseHongguoAppDetail(result map[string]any, seriesID string) (hongguoDetailEntry, error) {
	detail := nestedMap(result, "data", "video_data")
	returnedID := mapString(detail, "series_id_str", "series_id")
	if returnedID != seriesID {
		return hongguoDetailEntry{}, errors.New("红果 App 未返回所请求的剧集")
	}
	entry := hongguoDetailEntry{Drama: hongguoDramaFromAny(detail, "短剧"), VideoTypes: map[string]string{}}
	seriesType := mapString(detail, "content_type")
	seen := map[string]bool{}
	episodes := map[int]bool{}
	for _, row := range anyList(detail["video_list"]) {
		video, _ := row.(map[string]any)
		videoID := mapString(video, "vid")
		index, err := strconv.Atoi(mapString(video, "vid_index"))
		if err != nil || index < 1 || !hongguoNumericID.MatchString(videoID) {
			return entry, errors.New("红果 App 分集编号或视频 ID 无效")
		}
		if identifier := mapString(video, "series_id"); identifier != "" && identifier != seriesID {
			return entry, errors.New("红果 App 返回了其他剧集的分集")
		}
		if seen[videoID] || episodes[index] {
			return entry, errors.New("红果 App 返回了重复分集")
		}
		seen[videoID], episodes[index] = true, true
		contentType := mapString(video, "content_type")
		if contentType == "" {
			contentType = seriesType
		}
		entry.VideoTypes[videoID] = contentType
		entry.Chapters = append(entry.Chapters, Chapter{
			ID: providerChapterID(sourceHongguo, seriesID, videoID), Source: sourceHongguo,
			Title: fmt.Sprintf("第%d集", index), VideoURL: "hongguo-cenc://" + videoID, CurrentEpisode: rawEpisode(index),
		})
	}
	sort.Slice(entry.Chapters, func(left, right int) bool {
		leftIndex, _ := strconv.Atoi(entry.Chapters[left].EpisodeString(left + 1))
		rightIndex, _ := strconv.Atoi(entry.Chapters[right].EpisodeString(right + 1))
		return leftIndex < rightIndex
	})
	total, _ := strconv.Atoi(mapString(detail, "episode_cnt"))
	if len(entry.Chapters) == 0 || total > len(entry.Chapters) {
		return entry, errors.New("红果 App 未返回完整分集，已尝试其他详情入口")
	}
	for index, chapter := range entry.Chapters {
		if chapter.EpisodeString(index+1) != strconv.Itoa(index+1) {
			return entry, errors.New("红果 App 分集列表不连续")
		}
	}
	return entry, nil
}

func (downloader *Downloader) hongguoCachedDrama(drama Drama) Drama {
	source, seriesID, valid := splitProviderDramaID(drama.ID)
	if !valid || source != sourceHongguo {
		return drama
	}
	client := downloader.hongguoClient()
	client.mu.Lock()
	defer client.mu.Unlock()
	if cached, found := client.details[seriesID]; found && time.Now().Before(cached.ExpiresAt) {
		return mergeDramaMetadata(cached.Drama, drama)
	}
	return drama
}
