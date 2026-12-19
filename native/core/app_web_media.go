package core

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 网页端没有解密能力，且跨设备实时代理容易被源站限速。
// 因此对明文 MP4 线路采用「本机先缓存、浏览器渐进播放」的方式：
// 本机顺序下载到缓存文件，浏览器按 Range 逐步取已缓存部分，拖动与重播都直接命中本地文件。

const nativeWebMediaLimit = 6
const nativeWebMediaTTL = 45 * time.Minute
const nativeWebMediaWait = 60 * time.Second
const nativeWebMediaChunk = 1 << 20

type nativeWebMediaItem struct {
	mu       sync.Mutex
	token    string
	path     string
	total    int64
	written  int64
	done     bool
	err      error
	local    bool
	kind     string // mp4（整片）/ hls（本地 m3u8 + 分片目录）
	lastUsed time.Time
	started  time.Time
	cancel   context.CancelFunc
}

type nativeWebMediaCache struct {
	mu        sync.Mutex
	directory string
	items     map[string]*nativeWebMediaItem
}

func newNativeWebMediaCache(directory string) *nativeWebMediaCache {
	cache := &nativeWebMediaCache{directory: directory, items: map[string]*nativeWebMediaItem{}}
	_ = os.MkdirAll(directory, 0o755)
	return cache
}

func (item *nativeWebMediaItem) snapshot() (written, total int64, done bool, err error) {
	item.mu.Lock()
	defer item.mu.Unlock()
	return item.written, item.total, item.done, item.err
}

func (item *nativeWebMediaItem) advance(count int64) {
	item.mu.Lock()
	item.written += count
	item.mu.Unlock()
}

func (item *nativeWebMediaItem) setTotal(total int64) {
	item.mu.Lock()
	item.total = total
	item.mu.Unlock()
}

func (item *nativeWebMediaItem) finish() {
	item.mu.Lock()
	item.done = true
	item.mu.Unlock()
}

func (item *nativeWebMediaItem) fail(err error) {
	item.mu.Lock()
	item.err = err
	item.done = true
	item.mu.Unlock()
}

func (cache *nativeWebMediaCache) get(token string) *nativeWebMediaItem {
	cache.mu.Lock()
	item := cache.items[token]
	if item != nil {
		item.lastUsed = time.Now()
	}
	cache.mu.Unlock()
	return item
}

func (cache *nativeWebMediaCache) pruneLocked() {
	for token, item := range cache.items {
		if len(cache.items) <= nativeWebMediaLimit && time.Since(item.lastUsed) < nativeWebMediaTTL {
			continue
		}
		if item.cancel != nil {
			item.cancel()
		}
		if !item.local {
			_ = os.Remove(item.path)
		}
		delete(cache.items, token)
	}
}

func (cache *nativeWebMediaCache) open(engine *nativeEngine, media providerMedia) (*nativeWebMediaItem, error) {
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return nil, errors.New("无法初始化播放缓存")
	}
	token := hex.EncodeToString(raw)
	ctx, cancel := context.WithCancel(providerMediaContext(context.Background(), media.credentials))
	item := &nativeWebMediaItem{
		token: token, path: filepath.Join(cache.directory, token+".mp4"),
		total: -1, cancel: cancel, lastUsed: time.Now(), started: time.Now(),
	}
	cache.mu.Lock()
	cache.pruneLocked()
	cache.items[token] = item
	cache.mu.Unlock()
	go func() {
		if runSafely("webMedia.download", func() { item.download(engine, media, ctx) }) {
			item.fail(errors.New("播放缓存失败"))
		}
	}()
	return item, nil
}

// adopt 直接托管本机已下载的成品：只读引用，不复制、不缓存、也不会被清理。
// 整片 mp4 走 Range 直读；HLS 目录（m3u8 + 分片）交给 hls.js 读本地分片。
func (cache *nativeWebMediaCache) adopt(plan nativePlan) (*nativeWebMediaItem, error) {
	info, err := os.Stat(plan.URL)
	if err != nil || info.IsDir() {
		return nil, errors.New("本地文件不可用")
	}
	kind := "mp4"
	if strings.HasSuffix(strings.ToLower(plan.URL), ".m3u8") {
		kind = "hls"
	} else {
		if info.Size() <= 0 {
			return nil, errors.New("本地文件不可用")
		}
		if !nativeWebDirectlyPlayable(plan.URL) && !plan.Hevc {
			return nil, errors.New("本地文件浏览器无法直接解码")
		}
	}
	sum := sha256.Sum256([]byte(plan.URL))
	token := "local-" + hex.EncodeToString(sum[:12])
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if existing := cache.items[token]; existing != nil {
		existing.lastUsed = time.Now()
		return existing, nil
	}
	cache.pruneLocked()
	size := info.Size()
	item := &nativeWebMediaItem{
		token: token, path: plan.URL, total: size, written: size,
		done: true, local: true, kind: kind, lastUsed: time.Now(), started: time.Now(),
	}
	cache.items[token] = item
	return item, nil
}

func (item *nativeWebMediaItem) download(engine *nativeEngine, media providerMedia, ctx context.Context) {
	file, err := os.OpenFile(item.path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		item.fail(err)
		return
	}
	defer file.Close()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, media.URL, nil)
	if err != nil {
		item.fail(errors.New("播放地址无效"))
		return
	}
	request.Header.Set("User-Agent", userAgent)
	if media.Referer != "" {
		request.Header.Set("Referer", media.Referer)
	}
	client := *engine.downloader.client
	client.Timeout = 0
	response, err := engine.downloader.doMediaRequestWithClient(request, &client)
	if err != nil {
		item.fail(err)
		return
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK && response.StatusCode != http.StatusPartialContent {
		item.fail(fmt.Errorf("站源返回状态 %d", response.StatusCode))
		return
	}
	if response.ContentLength > 0 {
		item.setTotal(response.ContentLength)
	}
	buffer := make([]byte, 256<<10)
	for {
		count, readErr := response.Body.Read(buffer)
		if count > 0 {
			if _, writeErr := file.Write(buffer[:count]); writeErr != nil {
				item.fail(writeErr)
				return
			}
			item.advance(int64(count))
		}
		if readErr != nil {
			if readErr == io.EOF || errors.Is(readErr, context.Canceled) {
				item.finish()
			} else {
				item.fail(readErr)
			}
			return
		}
		select {
		case <-ctx.Done():
			item.finish()
			return
		default:
		}
	}
}

func (item *nativeWebMediaItem) wait(ctx context.Context, need int64, limit time.Duration) int64 {
	deadline := time.Now().Add(limit)
	for {
		written, _, done, err := item.snapshot()
		if err != nil || done || written >= need {
			return written
		}
		if time.Now().After(deadline) {
			return written
		}
		select {
		case <-time.After(150 * time.Millisecond):
		case <-ctx.Done():
			return written
		}
	}
}

func nativeWebIsPlaylistMedia(media providerMedia) bool {
	if media.Playlist != "" || len(media.HLSKey) > 0 {
		return true
	}
	lower := strings.ToLower(media.URL)
	if index := strings.Index(lower, "?"); index >= 0 {
		lower = lower[:index]
	}
	return strings.HasSuffix(lower, ".m3u8")
}

// 网页端播放入口：明文 MP4 走本机缓存渐进播放，HLS 仍走本机实时转发。
func (web *nativeWebServer) serveMediaOpen(writer http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodPost {
		writer.Header().Set("Allow", "POST")
		http.Error(writer, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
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
	if !nativeDramaAvailable(input.Drama) || !nativeChapterAvailable(input.Drama, input.Chapter) {
		http.Error(writer, "剧集信息无效", http.StatusBadRequest)
		return
	}
	engine := web.engine
	ctx, cancel := context.WithTimeout(request.Context(), 60*time.Second)
	defer cancel()
	// 本机已下载过这一集且浏览器能直读时，直接读本地：不联网、不复制、不占额外空间。
	// 先看客户端下载的成品，再看网页端自己下载的明文版。
	if localPlan, origin, ok := nativeWebLocalPlan(engine, input.Drama.ID, input.Index); ok {
		// 之前没有 ffmpeg 时下的 360p 明文已经过时，现在能转码就重下高清，避免一直看低清。
		if origin == "web" && nativeFFmpegPath() != "" && localPlan.Quality > 0 && localPlan.Quality < 720 && !nativeWebDirectlyPlayable(localPlan.URL) {
			if jobID, err := web.prepareWebEpisode(engine, input); err == nil {
				writeNativeWebJSON(writer, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{
					"mode": "preparing", "jobId": jobID, "route": 0,
				}})
				return
			}
		}
		plan, decision := web.preparePlayableLocal(engine, localPlan, writer, input.Hevc)
		if decision == "wait" {
			return
		}
		engine.webMu.Lock()
		localCache := engine.webMedia
		engine.webMu.Unlock()
		if decision != "play" {
			localCache = nil
		} else {
			// 播放的同时确保下载库里留了一份，后续直接从「本机」打开就有。
			goSafe("webMedia.ensureDownload", func() { web.ensureWebDownload(engine, input) })
		}
		if localCache != nil {
			if item, adoptErr := localCache.adopt(plan); adoptErr == nil {
				_, total, _, _ := item.snapshot()
				target, mode := "/api/media/"+item.token, "cache"
				if item.kind == "hls" {
					target, mode = "/api/hls/"+item.token+"/index.m3u8", "localhls"
				}
				writeNativeWebJSON(writer, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{
					"mode":    mode,
					"url":     target,
					"token":   item.token,
					"local":   true,
					"route":   0,
					"routes":  1,
					"total":   total,
					"quality": plan.Quality,
				}})
				return
			}
		}
	}
	// 正常通道：不预先解析地址，直接入队整集下载（mp4 与 HLS 一致）。
	// 地址解析交给下载任务自己做，省掉一次重复往返，点一下就能立刻看到进度。
	if !input.WebFallback {
		jobID, err := web.prepareWebEpisode(engine, input)
		if err != nil {
			http.Error(writer, publicError(err).Error(), http.StatusBadGateway)
			return
		}
		writeNativeWebJSON(writer, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{
			"mode":  "preparing",
			"jobId": jobID,
			"route": 0,
		}})
		return
	}
	task := Task{DramaID: input.Drama.ID, DramaTitle: input.Drama.Title, Chapter: input.Chapter, Index: input.Index, Web: true}
	media, err := engine.downloader.resolveProviderMedia(ctx, task)
	if err != nil {
		http.Error(writer, publicError(err).Error(), http.StatusBadGateway)
		return
	}
	choice := nativePlaybackChoices(media, input.Quality)
	if len(choice.media) == 0 {
		http.Error(writer, "站源未返回有效的播放地址", http.StatusBadGateway)
		return
	}
	route := input.WebRoute
	if route < 0 || route >= len(choice.media) {
		route = 0
	}
	payload := map[string]any{
		"route":     route,
		"routes":    len(choice.media),
		"quality":   choice.media[route].Quality,
		"qualities": choice.qualities,
	}
	// 走到这里说明是本机下载失败后的兜底请求：
	// HLS 走实时转发，MP4 走边下边播，保证用户不至于彻底点不动。
	if nativeWebIsPlaylistMedia(choice.media[route]) {
		choice.index = route
		plan, err := engine.nativeOpenPlayback(ctx, choice)
		if err != nil {
			http.Error(writer, publicError(err).Error(), http.StatusBadGateway)
			return
		}
		payload["mode"] = "live"
		payload["url"] = plan.URL
		payload["session"] = plan.Session
		writeNativeWebJSON(writer, http.StatusOK, map[string]any{"ok": true, "data": payload})
		return
	}
	engine.webMu.Lock()
	cache := engine.webMedia
	engine.webMu.Unlock()
	if cache == nil {
		http.Error(writer, "播放缓存未就绪", http.StatusInternalServerError)
		return
	}
	item, err := cache.open(engine, choice.media[route])
	if err != nil {
		http.Error(writer, err.Error(), http.StatusBadGateway)
		return
	}
	payload["mode"] = "cache"
	payload["url"] = "/api/media/" + item.token
	payload["token"] = item.token
	if _, total, _, _ := item.snapshot(); total > 0 {
		payload["total"] = total
	}
	writeNativeWebJSON(writer, http.StatusOK, map[string]any{"ok": true, "data": payload})
}

// prepareWebEpisode 把网页端点播的一集加入本机下载队列（强制走明文线路，编号与客户端分开）。
func (web *nativeWebServer) prepareWebEpisode(engine *nativeEngine, input nativeInput) (string, error) {
	jobID := nativeWebDownloadID(input.Drama.ID, input.Index)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	// 旧版本只能用明文 360p；现在有 ffmpeg 了，把这类低清成品作废重下高清。
	if nativeFFmpegPath() != "" {
		engine.downloads.mu.Lock()
		record := engine.downloads.jobs[jobID]
		upgrade := record != nil && record.State == "completed" &&
			record.ActualQuality > 0 && record.ActualQuality < 720
		engine.downloads.mu.Unlock()
		if upgrade {
			_ = engine.downloads.control(jobID, "remove")
		}
	}
	// 本机有 ffmpeg 时下最高清原片（之后由本机转码成 H.264 给浏览器）；
	// 没有 ffmpeg 就只能走站点明文 360p，否则手机端根本播不了。
	if _, err := engine.downloads.enqueueContext(ctx, nativeInput{
		Drama:   input.Drama,
		Entries: []nativeDownloadEpisode{{Chapter: input.Chapter, Index: input.Index}},
		Quality: input.Quality,
		WebMode: nativeFFmpegPath() == "",
		WebTask: true,
		Force:   true,
	}); err != nil {
		return "", err
	}
	return jobID, nil
}

// serveJob 供手机端轮询单集下载进度。
func (web *nativeWebServer) serveJob(writer http.ResponseWriter, request *http.Request) {
	id := strings.TrimSpace(request.URL.Query().Get("id"))
	if id == "" {
		http.Error(writer, "缺少任务编号", http.StatusBadRequest)
		return
	}
	manager := web.engine.downloads
	manager.mu.Lock()
	record := manager.jobs[id]
	payload := map[string]any{"id": id, "state": "missing"}
	if record != nil {
		payload = map[string]any{
			"id":       id,
			"state":    record.State,
			"bytes":    record.Bytes,
			"total":    record.Total,
			"progress": record.Progress,
			"quality":  record.ActualQuality,
			"error":    record.Error,
			"index":    record.Index,
		}
	}
	manager.mu.Unlock()
	writeNativeWebJSON(writer, http.StatusOK, map[string]any{"ok": true, "data": payload})
}

// serveReady 返回该剧已经加载到本机的集，供移动端展示「已加载」清单。
func (web *nativeWebServer) serveReady(writer http.ResponseWriter, request *http.Request) {
	drama := strings.TrimSpace(request.URL.Query().Get("drama"))
	if drama == "" {
		http.Error(writer, "缺少剧集编号", http.StatusBadRequest)
		return
	}
	manager := web.engine.downloads
	type readyCandidate struct {
		index   int
		quality int
		bytes   int64
		path    string
	}
	manager.mu.Lock()
	candidates := []readyCandidate{}
	for _, record := range manager.jobs {
		if record == nil || record.Drama.ID != drama {
			continue
		}
		if record.State != "completed" || record.File == "" || record.Archived {
			continue
		}
		candidates = append(candidates, readyCandidate{
			index:   record.Index,
			quality: record.ActualQuality,
			bytes:   record.Bytes,
			path:    filepath.Join(manager.jobDirectory(record.nativeDownloadJob), record.File),
		})
	}
	manager.mu.Unlock()
	items := []map[string]any{}
	for _, candidate := range candidates {
		// 能直接播的直接标为就绪；HEVC+CENC 的高清原片也算已下载，只是播放时先由本机转码。
		items = append(items, map[string]any{
			"index":     candidate.index,
			"quality":   candidate.quality,
			"bytes":     candidate.bytes,
			"transcode": !nativeWebDirectlyPlayable(candidate.path),
		})
	}
	sort.Slice(items, func(i, j int) bool {
		return items[i]["index"].(int) < items[j]["index"].(int)
	})
	if len(items) > 4000 {
		items = items[:4000]
	}
	writeNativeWebJSON(writer, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"items": items}})
}

func (web *nativeWebServer) serveMedia(writer http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodGet && request.Method != http.MethodHead {
		writer.Header().Set("Allow", "GET, HEAD")
		http.Error(writer, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	target := strings.Trim(strings.TrimPrefix(request.URL.Path, "/api/media/"), "/")
	token, _, _ := strings.Cut(target, "/")
	engine := web.engine
	engine.webMu.Lock()
	cache := engine.webMedia
	engine.webMu.Unlock()
	if cache == nil {
		http.NotFound(writer, request)
		return
	}
	item := cache.get(token)
	if item == nil {
		http.Error(writer, "播放缓存已失效，请重新播放", http.StatusGone)
		return
	}
	if request.URL.Query().Get("state") != "" {
		written, total, done, err := item.snapshot()
		message := ""
		if err != nil {
			message = publicError(err).Error()
		}
		writeNativeWebJSON(writer, http.StatusOK, map[string]any{
			"ok": true, "written": written, "total": total, "done": done, "error": message,
		})
		return
	}
	written, total, done, err := item.snapshot()
	if err != nil && written == 0 {
		http.Error(writer, publicError(err).Error(), http.StatusBadGateway)
		return
	}
	start, end, hasRange := nativeWebParseRange(request.Header.Get("Range"), total)
	if total > 0 && start >= total {
		writer.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", total))
		http.Error(writer, "range not satisfiable", http.StatusRequestedRangeNotSatisfiable)
		return
	}
	if end < 0 {
		end = start + nativeWebMediaChunk
	}
	if total > 0 && end > total-1 {
		end = total - 1
	}
	available := item.wait(request.Context(), end+1, nativeWebMediaWait)
	if available <= start {
		written, _, done, err = item.snapshot()
		if err != nil {
			http.Error(writer, publicError(err).Error(), http.StatusBadGateway)
			return
		}
		if done && written <= start {
			http.Error(writer, "播放缓存已结束", http.StatusRequestedRangeNotSatisfiable)
			return
		}
		http.Error(writer, "正在等待本机缓存，请稍后重试", http.StatusServiceUnavailable)
		return
	}
	last := available - 1
	if total > 0 && last > total-1 {
		last = total - 1
	}
	length := last - start + 1
	file, err := os.Open(item.path)
	if err != nil {
		http.Error(writer, "播放缓存读取失败", http.StatusInternalServerError)
		return
	}
	defer file.Close()
	totalText := "*"
	if total > 0 {
		totalText = strconv.FormatInt(total, 10)
	}
	writer.Header().Set("Content-Type", "video/mp4")
	writer.Header().Set("Accept-Ranges", "bytes")
	writer.Header().Set("Cache-Control", "no-store")
	if hasRange {
		writer.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%s", start, last, totalText))
		writer.Header().Set("Content-Length", strconv.FormatInt(length, 10))
		writer.WriteHeader(http.StatusPartialContent)
	} else {
		if total > 0 {
			writer.Header().Set("Content-Length", strconv.FormatInt(total, 10))
		}
		writer.WriteHeader(http.StatusOK)
	}
	if request.Method == http.MethodHead {
		return
	}
	if _, err := file.Seek(start, io.SeekStart); err != nil {
		return
	}
	_, _ = io.CopyN(writer, file, length)
}

func nativeWebParseRange(header string, total int64) (int64, int64, bool) {
	value := strings.TrimSpace(header)
	if !strings.HasPrefix(value, "bytes=") {
		return 0, -1, false
	}
	value = strings.TrimSpace(strings.TrimPrefix(value, "bytes="))
	if index := strings.Index(value, ","); index >= 0 {
		value = value[:index]
	}
	first, last, _ := strings.Cut(value, "-")
	start, err := strconv.ParseInt(strings.TrimSpace(first), 10, 64)
	if err != nil || start < 0 {
		return 0, -1, false
	}
	if strings.TrimSpace(last) == "" {
		if total > 0 {
			return start, total - 1, true
		}
		return start, -1, true
	}
	end, err := strconv.ParseInt(strings.TrimSpace(last), 10, 64)
	if err != nil || end < start {
		return start, -1, true
	}
	return start, end, true
}

// serveLocalHLS 把本机下载好的 HLS 目录直接放给浏览器：
// m3u8 里的分片与 key 全部改写成本机地址，hls.js 负责解封装与 AES-128 解密，全程不联网。
func (web *nativeWebServer) serveLocalHLS(writer http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodGet && request.Method != http.MethodHead {
		writer.Header().Set("Allow", "GET, HEAD")
		http.Error(writer, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	target := strings.Trim(strings.TrimPrefix(request.URL.Path, "/api/hls/"), "/")
	token, name, _ := strings.Cut(target, "/")
	if name == "" {
		name = "index.m3u8"
	}
	engine := web.engine
	engine.webMu.Lock()
	cache := engine.webMedia
	engine.webMu.Unlock()
	if cache == nil {
		http.NotFound(writer, request)
		return
	}
	item := cache.get(token)
	if item == nil || item.kind != "hls" {
		http.Error(writer, "本地剧集已失效，请重新播放", http.StatusGone)
		return
	}
	if strings.HasSuffix(strings.ToLower(name), ".m3u8") {
		raw, err := os.ReadFile(item.path)
		if err != nil {
			http.Error(writer, "本地播放列表读取失败", http.StatusInternalServerError)
			return
		}
		writer.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		writer.Header().Set("Cache-Control", "no-store")
		_, _ = writer.Write(rewriteNativeWebHLS(raw, token))
		return
	}
	if strings.ContainsAny(name, "\\/") || name == "." || name == ".." {
		http.Error(writer, "资源名无效", http.StatusBadRequest)
		return
	}
	directory := filepath.Dir(item.path)
	path := filepath.Join(directory, name)
	if !nativeWebInside(directory, path) {
		http.Error(writer, "资源名无效", http.StatusBadRequest)
		return
	}
	file, err := os.Open(path)
	if err != nil {
		http.Error(writer, "本地分片缺失", http.StatusNotFound)
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		http.Error(writer, "本地分片读取失败", http.StatusInternalServerError)
		return
	}
	switch strings.ToLower(filepath.Ext(name)) {
	case ".ts":
		writer.Header().Set("Content-Type", "video/mp2t")
	case ".m4s", ".mp4":
		writer.Header().Set("Content-Type", "video/mp4")
	case ".aac":
		writer.Header().Set("Content-Type", "audio/aac")
	default:
		writer.Header().Set("Content-Type", "application/octet-stream")
	}
	writer.Header().Set("Cache-Control", "no-store")
	http.ServeContent(writer, request, name, info.ModTime(), file)
}

var nativeWebHLSURI = regexp.MustCompile(`URI="([^"]+)"`)

// rewriteNativeWebHLS 把分片与密钥地址改写为本机地址，其余标签原样保留。
func rewriteNativeWebHLS(raw []byte, token string) []byte {
	lines := strings.Split(string(raw), "\n")
	out := make([]string, 0, len(lines)+2)
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "#") {
			if strings.HasPrefix(trimmed, "#EXT-X-KEY:") || strings.HasPrefix(trimmed, "#EXT-X-MAP:") {
				line = nativeWebHLSURI.ReplaceAllStringFunc(line, func(match string) string {
					group := nativeWebHLSURI.FindStringSubmatch(match)
					if len(group) < 2 {
						return match
					}
					inner := group[1]
					if inner == "" || strings.HasPrefix(inner, "http") || strings.HasPrefix(inner, "/") || strings.HasPrefix(inner, "data:") {
						return match
					}
					return `URI="/api/hls/` + token + "/" + inner + `"`
				})
			}
			out = append(out, line)
			continue
		}
		if strings.HasPrefix(trimmed, "http") {
			out = append(out, line)
			continue
		}
		out = append(out, "/api/hls/"+token+"/"+trimmed)
	}
	return []byte(strings.Join(out, "\n") + "\n")
}

// nativeWebDirectlyPlayable 判断本地成品能否直接交给浏览器：
// HLS 目录可以；mp4 要求是 H.264（avc1）且未加密，HEVC 与 CENC 浏览器都放不了。
func nativeWebDirectlyPlayable(path string) bool {
	lower := strings.ToLower(path)
	if strings.HasSuffix(lower, ".m3u8") {
		return true
	}
	if !strings.HasSuffix(lower, ".mp4") && !strings.HasSuffix(lower, ".m4v") {
		return false
	}
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	head := make([]byte, 256<<10)
	count, _ := io.ReadFull(file, head)
	if count < 12 {
		return false
	}
	// stsd 紧跟在文件头部的 moov 里，前 256KB 足够覆盖。
	for _, marker := range [][]byte{[]byte("encv"), []byte("enca"), []byte("hvc1"), []byte("hev1")} {
		if bytes.Contains(head[:count], marker) {
			return false
		}
	}
	return true
}

// nativeWebLocalPlan 依次尝试客户端下载与网页端下载，返回第一份浏览器能直读的成品。
func nativeWebLocalPlan(engine *nativeEngine, drama string, index int) (nativePlan, string, bool) {
	candidates := []struct {
		lookup func(string, int) (nativePlan, bool, error)
		origin string
	}{
		{engine.downloads.localPlan, "client"},
		{engine.downloads.localWebPlan, "web"},
	}
	for _, candidate := range candidates {
		plan, _, err := candidate.lookup(drama, index)
		if err != nil || !plan.Local {
			continue
		}
		return plan, candidate.origin, true
	}
	return nativePlan{}, "", false
}

// serveLibrary 汇总本机已下载、且浏览器能直读的剧集，供网页端「我的」页展示。
func (web *nativeWebServer) serveLibrary(writer http.ResponseWriter, request *http.Request) {
	manager := web.engine.downloads
	manager.mu.Lock()
	type entry struct {
		index   int
		quality int
		bytes   int64
		path    string
		drama   nativeDrama
	}
	candidates := []entry{}
	for _, record := range manager.jobs {
		if record == nil || record.State != "completed" || record.File == "" || record.Archived {
			continue
		}
		candidates = append(candidates, entry{
			index: record.Index, quality: record.ActualQuality, bytes: record.Bytes,
			path:  filepath.Join(manager.jobDirectory(record.nativeDownloadJob), record.File),
			drama: record.Drama,
		})
	}
	manager.mu.Unlock()

	type aggregate struct {
		drama     nativeDrama
		count     int
		bytes     int64
		last      int
		transcode int
	}
	order := []string{}
	grouped := map[string]*aggregate{}
	for _, candidate := range candidates {
		encrypted := !nativeWebDirectlyPlayable(candidate.path)
		key := candidate.drama.ID
		group, found := grouped[key]
		if !found {
			group = &aggregate{drama: candidate.drama}
			grouped[key] = group
			order = append(order, key)
		}
		group.count++
		group.bytes += candidate.bytes
		if encrypted {
			group.transcode++
		}
		if candidate.index > group.last {
			group.last = candidate.index
		}
	}
	items := []map[string]any{}
	for _, key := range order {
		group := grouped[key]
		items = append(items, map[string]any{
			"id":        group.drama.ID,
			"title":     group.drama.Title,
			"cover":     group.drama.Cover,
			"source":    group.drama.Source,
			"count":     group.count,
			"bytes":     group.bytes,
			"last":      group.last,
			"episodes":  group.drama.Episodes,
			"transcode": group.transcode,
		})
	}
	sort.Slice(items, func(i, j int) bool {
		return items[i]["count"].(int) > items[j]["count"].(int)
	})
	writeNativeWebJSON(writer, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"items": items}})
}

// ensureWebDownload 保证播放过的这一集在下载库里有记录（已有则不重复下载）。
func (web *nativeWebServer) ensureWebDownload(engine *nativeEngine, input nativeInput) {
	clientID := nativeDownloadID(input.Drama.ID, input.Index)
	webID := nativeWebDownloadID(input.Drama.ID, input.Index)
	engine.downloads.mu.Lock()
	_, hasClient := engine.downloads.jobs[clientID]
	_, hasWeb := engine.downloads.jobs[webID]
	engine.downloads.mu.Unlock()
	if hasClient || hasWeb {
		return
	}
	_, _ = web.prepareWebEpisode(engine, input)
}
