package core

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"
)

// 网页端下载管理：手机可以把分集缓存到电脑上，也能看到进度和取消。

func (web *nativeWebServer) serveDownloads(writer http.ResponseWriter, request *http.Request) {
	switch request.Method {
	case http.MethodGet, http.MethodHead:
		web.listDownloads(writer)
	case http.MethodPost:
		web.addDownload(writer, request)
	default:
		writer.Header().Set("Allow", "GET, HEAD, POST")
		http.Error(writer, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (web *nativeWebServer) listDownloads(writer http.ResponseWriter) {
	manager := web.engine.downloads
	manager.mu.Lock()
	items := []map[string]any{}
	for _, record := range manager.jobs {
		if record == nil || !record.Web {
			continue
		}
		items = append(items, map[string]any{
			"id":       record.ID,
			"index":    record.Index,
			"title":    record.Drama.Title,
			"dramaId":  record.Drama.ID,
			"source":   record.Drama.Source,
			"state":    record.State,
			"progress": record.Progress,
			"bytes":    record.Bytes,
			"total":    record.Total,
			"quality":  record.ActualQuality,
			"error":    record.Error,
			"created":  record.Created,
		})
	}
	manager.mu.Unlock()
	sort.Slice(items, func(i, j int) bool {
		return items[i]["created"].(int64) > items[j]["created"].(int64)
	})
	if len(items) > 200 {
		items = items[:200]
	}
	writeNativeWebJSON(writer, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"items": items}})
}

func (web *nativeWebServer) addDownload(writer http.ResponseWriter, request *http.Request) {
	body, err := io.ReadAll(io.LimitReader(request.Body, nativeWebMaxBody+1))
	if err != nil || len(body) > nativeWebMaxBody {
		http.Error(writer, "请求内容过大", http.StatusRequestEntityTooLarge)
		return
	}
	var input nativeInput
	if json.Unmarshal(body, &input) != nil {
		http.Error(writer, "请求格式无效", http.StatusBadRequest)
		return
	}
	if !nativeDramaAvailable(input.Drama) {
		http.Error(writer, "剧集信息无效", http.StatusBadRequest)
		return
	}
	entries := input.Entries
	if len(entries) == 0 {
		entries = []nativeDownloadEpisode{{Chapter: input.Chapter, Index: input.Index}}
	}
	if len(entries) > 200 {
		http.Error(writer, "一次最多缓存 200 集", http.StatusBadRequest)
		return
	}
	for _, entry := range entries {
		if entry.Index < 1 || !nativeChapterAvailable(input.Drama, entry.Chapter) {
			http.Error(writer, "剧集信息无效", http.StatusBadRequest)
			return
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	added, err := web.engine.downloads.enqueueContext(ctx, nativeInput{
		Drama:   input.Drama,
		Entries: entries,
		Quality: input.Quality,
		WebMode: nativeFFmpegPath() == "",
		WebTask: true,
		Force:   true,
	})
	if err != nil {
		http.Error(writer, publicError(err).Error(), http.StatusBadGateway)
		return
	}
	jobID := nativeWebDownloadID(input.Drama.ID, entries[0].Index)
	writeNativeWebJSON(writer, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{
		"jobId": jobID, "added": added,
	}})
}

func (web *nativeWebServer) serveDownloadCancel(writer http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodPost {
		writer.Header().Set("Allow", "POST")
		http.Error(writer, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(io.LimitReader(request.Body, 4096))
	if err != nil {
		http.Error(writer, "请求无效", http.StatusBadRequest)
		return
	}
	var payload struct {
		ID         string `json:"id"`
		All        bool   `json:"all"`
		FailedOnly bool   `json:"failedOnly"`
		Action     string `json:"action"`
	}
	if json.Unmarshal(body, &payload) != nil {
		http.Error(writer, "请求无效", http.StatusBadRequest)
		return
	}
	action := strings.TrimSpace(payload.Action)
	switch action {
	case "":
		// 网页上点「取消」默认彻底移除，避免只挂个「已暂停」还占着队列。
		action = "remove"
	case "remove", "pause", "resume":
	default:
		http.Error(writer, "不支持的操作", http.StatusBadRequest)
		return
	}
	manager := web.engine.downloads
	targets := []string{}
	if payload.All {
		manager.mu.Lock()
		for id, record := range manager.jobs {
			if record == nil || !record.Web {
				continue
			}
			if record.State == "completed" {
				continue
			}
			if payload.FailedOnly && record.State != "failed" {
				continue
			}
			targets = append(targets, id)
		}
		manager.mu.Unlock()
	} else {
		id := strings.TrimSpace(payload.ID)
		if id == "" {
			http.Error(writer, "缺少任务编号", http.StatusBadRequest)
			return
		}
		targets = append(targets, id)
	}
	failed := []string{}
	for _, id := range targets {
		if err := manager.control(id, action); err != nil {
			failed = append(failed, id)
		}
	}
	if len(failed) > 0 && len(failed) == len(targets) {
		http.Error(writer, "取消失败，请稍后重试", http.StatusBadGateway)
		return
	}
	writeNativeWebJSON(writer, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{
		"action": action, "count": len(targets) - len(failed),
	}})
}
