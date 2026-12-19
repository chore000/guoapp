package core

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var nativeStreamTokenCounter atomic.Uint64

type nativeStreamAsset struct {
	address     string
	data        []byte
	contentType string
	total       int64
	etag        string
	modified    string
}

type nativeStreamSession struct {
	credentials *providerMediaCredentials
	mu          sync.Mutex
	assets      map[string]nativeStreamAsset
	// 同一集的其他 CDN 节点：某个节点卡住或连不上时换节点续传。
	fallbacks []string
	failed    map[string]time.Time
	referer   string
	key       []byte
	ctx       context.Context
	cancel    context.CancelFunc
	lastUsed  time.Time
}

var (
	nativeMediaAttemptTimeout = 6 * time.Second
	nativeMediaAttemptLimit   = 3
	nativeMediaIdleTimeout    = 12 * time.Second
	nativeMediaFailedCooldown = 5 * time.Minute
)

// nativeIdleBody 在两次读到数据之间计时，超时即取消请求，
// 避免上游节点半死（TCP 卡住）时播放器一直干等。
type nativeIdleBody struct {
	body    io.ReadCloser
	timer   *time.Timer
	timeout time.Duration
}

func newNativeIdleBody(body io.ReadCloser, timeout time.Duration, onIdle func()) *nativeIdleBody {
	reader := &nativeIdleBody{body: body, timeout: timeout}
	reader.timer = time.AfterFunc(timeout, onIdle)
	return reader
}

func (reader *nativeIdleBody) Read(buffer []byte) (int, error) {
	read, err := reader.body.Read(buffer)
	if read > 0 {
		reader.timer.Reset(reader.timeout)
	}
	return read, err
}

func (reader *nativeIdleBody) Close() error {
	reader.timer.Stop()
	return reader.body.Close()
}

type nativeStreamServer struct {
	mu         sync.Mutex
	downloader *Downloader
	address    string
	sessions   map[string]*nativeStreamSession
	server     *http.Server
}

func (stream *nativeStreamServer) nativeRequest(request *http.Request) (*http.Response, error) {
	client := *stream.downloader.client
	client.Timeout = 0
	return stream.downloader.doMediaRequestWithClient(request, &client)
}

var nativePlaylistURI = regexp.MustCompile(`URI="([^"]+)"`)

func newNativeStreamServer(d *Downloader) (*nativeStreamServer, error) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, errors.New("无法初始化本机播放器")
	}
	stream := &nativeStreamServer{downloader: d, address: "http://" + listener.Addr().String(), sessions: map[string]*nativeStreamSession{}}
	server := &http.Server{Handler: http.HandlerFunc(stream.nativeServe), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16384}
	stream.server = server
	goSafe("stream.serve", func() { _ = server.Serve(listener) })
	return stream, nil
}

func (stream *nativeStreamServer) nativeOpen(media providerMedia) (string, string) {
	return stream.nativeOpenWithFallbacks(media, nil)
}

// nativeOpenWithFallbacks 额外登记同一集的其他线路地址，供节点故障时切换。
func (stream *nativeStreamServer) nativeOpenWithFallbacks(media providerMedia, extras []providerMedia) (string, string) {
	tokenBytes := make([]byte, 24)
	if _, err := rand.Read(tokenBytes); err != nil {
		// 系统随机源不可用时也不能 panic：导出函数里的 panic 会直接带走整个进程。
		binary.LittleEndian.PutUint64(tokenBytes[0:8], uint64(time.Now().UnixNano()))
		binary.LittleEndian.PutUint64(tokenBytes[8:16], nativeStreamTokenCounter.Add(1))
		binary.LittleEndian.PutUint64(tokenBytes[16:24], uint64(os.Getpid()))
	}
	token := hex.EncodeToString(tokenBytes)
	ctx, cancel := context.WithCancel(providerMediaContext(context.Background(), media.credentials))
	session := &nativeStreamSession{assets: map[string]nativeStreamAsset{}, fallbacks: nativeFallbackAddresses(media.URL, extras), failed: map[string]time.Time{}, referer: media.Referer, key: media.HLSKey, ctx: ctx, cancel: cancel, lastUsed: time.Now(), credentials: media.credentials}
	stream.mu.Lock()
	for id, old := range stream.sessions {
		if time.Since(old.lastUsed) > 10*time.Minute {
			old.cancel()
			delete(stream.sessions, id)
		}
	}
	if len(stream.sessions) >= 8 {
		oldest := ""
		for id, old := range stream.sessions {
			if oldest == "" || old.lastUsed.Before(stream.sessions[oldest].lastUsed) {
				oldest = id
			}
		}
		stream.sessions[oldest].cancel()
		delete(stream.sessions, oldest)
	}
	stream.sessions[token] = session
	stream.mu.Unlock()
	entry := nativeStreamAsset{address: media.URL, contentType: "video/mp4"}
	isHLS := media.Playlist != "" || len(media.HLSKey) > 0
	if parsed, err := url.Parse(media.URL); err == nil {
		pathLower := strings.ToLower(parsed.Path)
		if strings.HasSuffix(pathLower, ".m3u8") {
			isHLS = true
		}
	}
	if isHLS {
		entry.contentType = "application/vnd.apple.mpegurl"
	}
	if media.Playlist != "" {
		entry.data = []byte(media.Playlist)
		entry.contentType = "application/vnd.apple.mpegurl"
	}
	return stream.nativeAsset(token, session, entry), token
}

func (stream *nativeStreamServer) nativeRelease(token string) {
	stream.mu.Lock()
	if session := stream.sessions[token]; session != nil {
		session.cancel()
		delete(stream.sessions, token)
	}
	stream.mu.Unlock()
}

// nativeFallbackAddresses 收集同一集的其他线路地址：其他域名优先，同域的其他路径其次。
func nativeFallbackAddresses(primary string, extras []providerMedia) []string {
	primaryHost := hostOfAddress(primary)
	var differentHost, sameHost []string
	seen := map[string]bool{primary: true}
	for _, extra := range extras {
		address := strings.TrimSpace(extra.URL)
		if address == "" || seen[address] || !isProviderHTTPMediaURL(address) {
			continue
		}
		seen[address] = true
		if host := hostOfAddress(address); host != "" && host != primaryHost {
			differentHost = append(differentHost, address)
			continue
		}
		sameHost = append(sameHost, address)
	}
	return append(differentHost, sameHost...)
}

func hostOfAddress(address string) string {
	parsed, err := url.Parse(address)
	if err != nil {
		return ""
	}
	return parsed.Hostname()
}

// candidateAddresses 返回本次可尝试的节点：首选地址在前，冷却中的失败节点跳过。
func (session *nativeStreamSession) candidateAddresses(primary string) []string {
	session.mu.Lock()
	defer session.mu.Unlock()
	candidates := []string{primary}
	for _, address := range session.fallbacks {
		if address == primary {
			continue
		}
		if failedAt, found := session.failed[address]; found && time.Since(failedAt) < nativeMediaFailedCooldown {
			continue
		}
		candidates = append(candidates, address)
	}
	if len(candidates) > nativeMediaAttemptLimit {
		candidates = candidates[:nativeMediaAttemptLimit]
	}
	return candidates
}

func (session *nativeStreamSession) markAddressFailed(address string) {
	session.mu.Lock()
	defer session.mu.Unlock()
	if session.failed == nil {
		session.failed = map[string]time.Time{}
	}
	session.failed[address] = time.Now()
}

// promoteAddress 记住可用节点，后续分段请求直接从该节点续传。
func (session *nativeStreamSession) promoteAddress(id, address string) {
	session.mu.Lock()
	defer session.mu.Unlock()
	current, found := session.assets[id]
	if !found || current.address == address {
		return
	}
	current.address = address
	session.assets[id] = current
}

func (stream *nativeStreamServer) nativeAsset(token string, session *nativeStreamSession, asset nativeStreamAsset) string {
	digest := sha256.Sum256([]byte(asset.address + "\x00" + asset.contentType))
	extension := ".ts"
	if parsed, err := url.Parse(asset.address); err == nil {
		switch candidate := strings.ToLower(path.Ext(parsed.Path)); candidate {
		case ".m3u8", ".ts", ".m4s", ".mp4", ".aac", ".m4a", ".mp3", ".vtt", ".webvtt", ".key":
			extension = candidate
		}
	}
	switch asset.contentType {
	case "application/vnd.apple.mpegurl":
		extension = ".m3u8"
	case "application/octet-stream":
		extension = ".key"
	case "video/mp4":
		extension = ".mp4"
	}
	id := hex.EncodeToString(digest[:12]) + extension
	session.mu.Lock()
	if previous, found := session.assets[id]; !found || len(previous.data) == 0 || len(asset.data) > 0 {
		session.assets[id] = asset
	}
	session.mu.Unlock()
	return stream.address + "/" + token + "/" + id
}

func (stream *nativeStreamServer) nativeRewrite(token string, session *nativeStreamSession, body, base string) (string, error) {
	var output []string
	nextPlaylist := false
	for _, line := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
		text := strings.TrimSpace(line)
		rewrite := func(reference string, key bool, contentType string) string {
			if strings.HasPrefix(reference, "data:") {
				return reference
			}
			parsed, err := url.Parse(base)
			if err != nil {
				return ""
			}
			relative, err := url.Parse(reference)
			if err != nil {
				return ""
			}
			address := parsed.ResolveReference(relative).String()
			if !isProviderHTTPMediaURL(address) {
				return ""
			}
			asset := nativeStreamAsset{address: address, contentType: contentType}
			if key && len(session.key) == 16 {
				asset.data = append([]byte{}, session.key...)
				asset.contentType = "application/octet-stream"
			}
			return stream.nativeAsset(token, session, asset)
		}
		if text != "" && !strings.HasPrefix(text, "#") {
			contentType := ""
			if nextPlaylist {
				contentType = "application/vnd.apple.mpegurl"
			}
			line = rewrite(text, false, contentType)
			nextPlaylist = false
			if line == "" {
				return "", errors.New("播放列表中的媒体地址无效")
			}
		} else if strings.Contains(text, "URI=") {
			invalid := false
			line = nativePlaylistURI.ReplaceAllStringFunc(line, func(match string) string {
				reference := nativePlaylistURI.FindStringSubmatch(match)[1]
				key := strings.HasPrefix(text, "#EXT-X-KEY:") || strings.HasPrefix(text, "#EXT-X-SESSION-KEY:")
				contentType := ""
				switch {
				case key:
					contentType = "application/octet-stream"
				case strings.HasPrefix(text, "#EXT-X-MAP:"):
					contentType = "video/mp4"
				case strings.HasPrefix(text, "#EXT-X-MEDIA:"), strings.HasPrefix(text, "#EXT-X-I-FRAME-STREAM-INF:"), strings.HasPrefix(text, "#EXT-X-RENDITION-REPORT:"):
					contentType = "application/vnd.apple.mpegurl"
				}
				updated := rewrite(reference, key, contentType)
				if updated == "" {
					invalid = true
				}
				return "URI=\"" + updated + "\""
			})
			if invalid {
				return "", errors.New("播放列表中的附属地址无效")
			}
		}
		if strings.HasPrefix(text, "#EXT-X-STREAM-INF:") {
			nextPlaylist = true
		}
		output = append(output, line)
	}
	return strings.Join(output, "\n"), nil
}

func (stream *nativeStreamServer) nativeServe(writer http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodGet && request.Method != http.MethodHead {
		writer.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	parts := strings.Split(strings.Trim(request.URL.Path, "/"), "/")
	if len(parts) != 2 {
		http.NotFound(writer, request)
		return
	}
	stream.mu.Lock()
	session := stream.sessions[parts[0]]
	if session != nil {
		session.lastUsed = time.Now()
	}
	stream.mu.Unlock()
	if session == nil {
		http.Error(writer, "播放已结束", http.StatusGone)
		return
	}
	session.mu.Lock()
	asset, found := session.assets[parts[1]]
	session.mu.Unlock()
	if !found {
		http.NotFound(writer, request)
		return
	}
	ctx, cancel := context.WithCancel(providerMediaContext(request.Context(), session.credentials))
	defer cancel()
	stop := context.AfterFunc(session.ctx, cancel)
	defer stop()
	writer.Header().Set("Cache-Control", "no-store")
	if len(asset.data) > 0 && asset.total > int64(len(asset.data)) {
		if stream.nativeServePrefix(ctx, writer, request, session, asset) {
			return
		}
		asset.data = nil
	}
	if len(asset.data) > 0 {
		if strings.Contains(asset.contentType, "mpegurl") {
			body, err := stream.nativeRewrite(parts[0], session, string(asset.data), asset.address)
			if err != nil {
				http.Error(writer, err.Error(), http.StatusBadGateway)
				return
			}
			writer.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			if request.Method == http.MethodGet {
				_, _ = io.WriteString(writer, body)
			}
		} else {
			writer.Header().Set("Content-Type", asset.contentType)
			if asset.etag != "" {
				writer.Header().Set("ETag", asset.etag)
			}
			http.ServeContent(writer, request, parts[1], time.Time{}, bytes.NewReader(asset.data))
		}
		return
	}
	candidates := session.candidateAddresses(asset.address)
	var response *http.Response
	var upstream *http.Request
	workingAddress := asset.address
	var lastErr error
	var lastStatus int
	for _, candidate := range candidates {
		attempt, err := http.NewRequestWithContext(ctx, request.Method, candidate, nil)
		if err != nil {
			lastErr = err
			continue
		}
		attempt.Header.Set("User-Agent", userAgent)
		attempt.Header.Set("Referer", session.referer)
		for _, name := range []string{"Range", "If-Range"} {
			if value := request.Header.Get(name); value != "" {
				attempt.Header.Set(name, value)
			}
		}
		attemptCtx, attemptCancel := context.WithCancel(ctx)
		defer attemptCancel()
		timer := time.AfterFunc(nativeMediaAttemptTimeout, attemptCancel)
		attempted, err := stream.nativeRequest(attempt.WithContext(attemptCtx))
		timer.Stop()
		if err != nil {
			attemptCancel()
			session.markAddressFailed(candidate)
			lastErr = err
			continue
		}
		if attempted.StatusCode >= 500 {
			_, _ = io.Copy(io.Discard, io.LimitReader(attempted.Body, 8<<10))
			attempted.Body.Close()
			attemptCancel()
			session.markAddressFailed(candidate)
			lastStatus = attempted.StatusCode
			lastErr = fmt.Errorf("上游返回 HTTP %d", attempted.StatusCode)
			continue
		}
		response, upstream, workingAddress = attempted, attempt, candidate
		break
	}
	if response == nil {
		message := "上游媒体节点无响应"
		if lastErr != nil {
			message = lastErr.Error()
		}
		if stream.downloader != nil {
			stream.downloader.recordDiagnostic(diagnosticEvent{
				Event:      "stream_upstream_error",
				Host:       hostOfAddress(asset.address),
				HTTPStatus: lastStatus,
				Message:    fmt.Sprintf("代理上游媒体失败（已尝试 %d 个节点）: %s, url: %s", len(candidates), message, asset.address),
			})
		}
		writer.Header().Set("X-App-Error", message)
		http.Error(writer, fmt.Sprintf("读取媒体失败: %s", message), http.StatusBadGateway)
		return
	}
	defer response.Body.Close()
	if workingAddress != asset.address {
		asset.address = workingAddress
		session.promoteAddress(parts[1], workingAddress)
	}
	if response.StatusCode != http.StatusOK && response.StatusCode != http.StatusPartialContent {
		body, _ := io.ReadAll(io.LimitReader(response.Body, 64<<10))
		err := stream.downloader.catalogResponseError(upstream, response, body)
		errStr := err.Error()
		stream.downloader.recordDiagnostic(diagnosticEvent{
			Event:      "stream_upstream_status",
			Host:       hostOfAddress(workingAddress),
			HTTPStatus: response.StatusCode,
			Message:    fmt.Sprintf("上游返回错误状态: %d, err: %v", response.StatusCode, err),
		})
		writer.Header().Set("X-App-Error", errStr)
		http.Error(writer, errStr, response.StatusCode)
		return
	}
	contentType := strings.ToLower(response.Header.Get("Content-Type"))
	finalURL := upstream.URL
	if response.Request != nil && response.Request.URL != nil {
		finalURL = response.Request.URL
	}
	playlist := strings.Contains(asset.contentType, "mpegurl") || strings.Contains(contentType, "mpegurl") || strings.HasSuffix(strings.ToLower(finalURL.Path), ".m3u8") || strings.Contains(strings.ToLower(finalURL.String()), "m3u8") || len(session.key) > 0
	body := newNativeIdleBody(response.Body, nativeMediaIdleTimeout, cancel)
	defer body.Close()
	reader := bufio.NewReader(body)
	if !playlist && request.Method == http.MethodGet {
		peek, _ := reader.Peek(512)
		if strings.HasPrefix(strings.TrimSpace(strings.TrimPrefix(string(peek), "\ufeff")), "#EXTM3U") {
			playlist = true
		}
	}
	if playlist && request.Method == http.MethodHead {
		writer.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		writer.WriteHeader(http.StatusOK)
		return
	}
	if playlist && request.Method == http.MethodGet {
		body, err := io.ReadAll(io.LimitReader(reader, 4<<20+1))
		if err != nil || len(body) > 4<<20 {
			http.Error(writer, "播放列表过大或读取失败", http.StatusBadGateway)
			return
		}
		text := strings.TrimSpace(strings.TrimPrefix(string(body), "\ufeff"))
		if strings.HasPrefix(text, "#EXTM3U") {
			rewritten, err := stream.nativeRewrite(parts[0], session, text, finalURL.String())
			if err != nil {
				http.Error(writer, err.Error(), http.StatusBadGateway)
				return
			}
			writer.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			_, _ = io.WriteString(writer, rewritten)
			return
		}
		fullReader := io.MultiReader(bytes.NewReader(body), reader)
		for _, name := range []string{"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges", "ETag", "Last-Modified"} {
			if value := response.Header.Get(name); value != "" {
				writer.Header().Set(name, value)
			}
		}
		if !strings.Contains(strings.ToLower(writer.Header().Get("Content-Type")), "video") {
			writer.Header().Set("Content-Type", "video/mp4")
		}
		writer.WriteHeader(response.StatusCode)
		_, _ = io.Copy(writer, fullReader)
		return
	}
	for _, name := range []string{"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges", "ETag", "Last-Modified"} {
		if value := response.Header.Get(name); value != "" {
			writer.Header().Set(name, value)
		}
	}
	writer.WriteHeader(response.StatusCode)
	if request.Method == http.MethodGet {
		_, _ = io.Copy(writer, reader)
	}
}
