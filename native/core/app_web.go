package core

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed all:web
var nativeWebAssets embed.FS

var nativeWebFiles = func() fs.FS {
	sub, _ := fs.Sub(nativeWebAssets, "web")
	return sub
}()

const nativeWebDefaultPort = 8977
const nativeWebMaxBody = 1 << 20

var nativeWebTokenPattern = regexp.MustCompile(`^[0-9a-f]{48}$`)
var nativeWebAssetPattern = regexp.MustCompile(`^[0-9a-f]{24}\.(m3u8|ts|m4s|mp4|aac|m4a|mp3|vtt|webvtt|key)$`)

// 网页端只允许调用只读与播放相关的能力，下载目录迁移、设置修改等操作不对外开放。
var nativeWebActions = map[string]bool{
	"rankingBoards":         true,
	"rankings":              true,
	"categories":            true,
	"catalog":               true,
	"cached":                true,
	"detail":                true,
	"metadata":              true,
	"resolve":               true,
	"fallback":              true,
	"release":               true,
	"cancelPlayback":        true,
	"suggestions":           true,
	"recommendations":       true,
	"cachedRecommendations": true,
	"sourceStatus":          true,
	"danmaku":               true,
}

type nativeWebOptions struct {
	Enabled bool   `json:"enabled"`
	Port    int    `json:"port"`
	Token   string `json:"token"`
}

type nativeWebServer struct {
	engine   *nativeEngine
	listener net.Listener
	server   *http.Server
	port     int
	token    string
	started  time.Time
	// 源可达性缓存：只向移动端暴露当前连得上的源，避免点到就用不了。
	sourceMu    sync.Mutex
	sourceAt    time.Time
	sourceOK    map[string]bool
	sourceFails map[string]int
	sourceBusy  bool
}

func (engine *nativeEngine) nativeWeb(_ context.Context, command string, options nativeWebOptions) (any, error) {
	switch command {
	case "start":
		return engine.startNativeWeb(options)
	case "stop":
		engine.stopNativeWeb()
		return map[string]any{"running": false}, nil
	case "status":
		engine.webMu.Lock()
		web := engine.web
		engine.webMu.Unlock()
		if web == nil {
			return map[string]any{"running": false, "port": nativeWebDefaultPort}, nil
		}
		return map[string]any{
			"running":   true,
			"port":      web.port,
			"token":     web.token,
			"addresses": nativeWebAddresses(web.port),
			"started":   web.started.UnixMilli(),
		}, nil
	}
	return nil, errors.New("不支持的网页服务操作")
}

func (engine *nativeEngine) startNativeWeb(options nativeWebOptions) (any, error) {
	port := options.Port
	if port <= 0 {
		port = nativeWebDefaultPort
	}
	if port < 1024 || port > 65535 {
		return nil, errors.New("网页访问端口需要介于 1024 与 65535 之间")
	}
	token := strings.TrimSpace(options.Token)
	if len(token) > 64 {
		return nil, errors.New("网页访问口令过长")
	}
	engine.webMu.Lock()
	defer engine.webMu.Unlock()
	if engine.web != nil {
		engine.web.shutdown()
		engine.web = nil
	}
	listener, err := net.Listen("tcp4", net.JoinHostPort("0.0.0.0", strconv.Itoa(port)))
	if err != nil {
		return nil, errors.New("无法打开网页访问端口，请更换端口后重试")
	}
	web := &nativeWebServer{engine: engine, listener: listener, port: port, token: token, started: time.Now()}
	server := &http.Server{
		Handler:           http.HandlerFunc(web.serve),
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       90 * time.Second,
		MaxHeaderBytes:    1 << 16,
	}
	web.server = server
	goSafe("web.serve", func() { _ = server.Serve(listener) })
	goSafe("web.refreshReachability", web.refreshSourceReachability)
	engine.web = web
	return map[string]any{
		"running":   true,
		"port":      port,
		"token":     token,
		"addresses": nativeWebAddresses(port),
		"started":   web.started.UnixMilli(),
	}, nil
}

func (engine *nativeEngine) stopNativeWeb() {
	engine.webMu.Lock()
	web := engine.web
	engine.web = nil
	engine.webMu.Unlock()
	if web != nil {
		web.shutdown()
	}
}

func (web *nativeWebServer) shutdown() {
	if web.server != nil {
		_ = web.server.Close()
	}
	if web.listener != nil {
		_ = web.listener.Close()
	}
}

func nativeWebAddresses(port int) []string {
	items := []string{}
	seen := map[string]bool{}
	interfaces, err := net.Interfaces()
	if err != nil {
		return items
	}
	for _, item := range interfaces {
		if item.Flags&net.FlagUp == 0 || item.Flags&net.FlagLoopback != 0 {
			continue
		}
		addresses, err := item.Addrs()
		if err != nil {
			continue
		}
		for _, address := range addresses {
			value := address.String()
			host, _, _ := strings.Cut(value, "/")
			host, _, _ = strings.Cut(strings.Trim(host, "[]"), "%")
			ip := net.ParseIP(host)
			if ip == nil || ip.To4() == nil || !ip.IsPrivate() || seen[host] {
				continue
			}
			seen[host] = true
			items = append(items, "http://"+net.JoinHostPort(host, strconv.Itoa(port)))
		}
	}
	if len(items) == 0 {
		items = append(items, "http://"+net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	}
	return items
}

func (web *nativeWebServer) authorized(request *http.Request) bool {
	if web.token == "" {
		return true
	}
	if value := request.Header.Get("X-Web-Token"); value != "" {
		return subtleEqual(value, web.token)
	}
	if value := request.URL.Query().Get("token"); value != "" {
		return subtleEqual(value, web.token)
	}
	if cookie, err := request.Cookie("zgj_web_token"); err == nil {
		return subtleEqual(cookie.Value, web.token)
	}
	return false
}

func subtleEqual(left, right string) bool {
	if len(left) != len(right) {
		return false
	}
	result := byte(0)
	for index := 0; index < len(left); index++ {
		result |= left[index] ^ right[index]
	}
	return result == 0
}

func (web *nativeWebServer) serve(writer http.ResponseWriter, request *http.Request) {
	path := request.URL.Path
	if !web.authorized(request) {
		if strings.HasPrefix(path, "/api/") {
			http.Error(writer, "网页访问口令无效", http.StatusUnauthorized)
			return
		}
		web.serveStatic(writer, request)
		return
	}
	switch {
	case path == "/api/invoke":
		web.serveInvoke(writer, request)
	case strings.HasPrefix(path, "/api/media/"):
		web.serveMedia(writer, request)
	case path == "/api/media":
		web.serveMediaOpen(writer, request)
	case strings.HasPrefix(path, "/api/hls/"):
		web.serveLocalHLS(writer, request)
	case strings.HasPrefix(path, "/api/stream/"):
		web.serveStream(writer, request)
	case path == "/api/cover":
		web.serveCover(writer, request)
	case path == "/api/job":
		web.serveJob(writer, request)
	case path == "/api/ready":
		web.serveReady(writer, request)
	case path == "/api/library":
		web.serveLibrary(writer, request)
	case path == "/api/downloads":
		web.serveDownloads(writer, request)
	case path == "/api/download/cancel":
		web.serveDownloadCancel(writer, request)
	case path == "/api/transcode":
		web.serveTranscode(writer, request)
	case path == "/api/hello":
		web.serveHello(writer, request)
	default:
		web.serveStatic(writer, request)
	}
}

func (web *nativeWebServer) serveHello(writer http.ResponseWriter, _ *http.Request) {
	web.ensureSourceFreshness()
	writeNativeWebJSON(writer, http.StatusOK, map[string]any{
		"ok":      true,
		"running": true,
		"port":    web.port,
		"secure":  web.token != "",
		"started": web.started.UnixMilli(),
		"sources": web.visibleSources(),
	})
}

// nativeWebSourceTTL 源可达性缓存时长：过期后在后台重探，失败过的源能自动回来。
const nativeWebSourceTTL = 3 * time.Minute

// nativeWebSourceEntry 是移动端可见的源条目。
type nativeWebSourceEntry struct {
	id     string
	name   string
	pinned bool // 自带多镜像回退的源，入口探测不可靠，始终展示
}

func nativeWebSourceEntries() []nativeWebSourceEntry {
	known := []struct {
		id     string
		name   string
		pinned bool
	}{
		{sourceHongguo, "红果", false},
		// 黄果 AI 主域常年不通，真正可用的是动态镜像（thu.agdkczeyx.cc 等），
		// 取流本身会并行试十几个候选，入口 HEAD 探测对它没有预判意义，因此常驻展示。
		{sourceHuangguoAI, "黄果 AI", true},
		{sourceHuangguoVideo, "黄果视频", false},
		{sourceHuangdou, "黄豆", false},
		{sourceHuangju, "剧果", false},
		{sourceYeguo, "野果", false},
		{sourceDSD, "帝果", false},
		{sourceCloudFront, "黄果旧版", true},
		{sourceSorani, "青空", false},
		{sourceGuipian, "鬼片", false},
		{sourceHanxiaoquan, "韩小圈", false},
	}
	entries := []nativeWebSourceEntry{}
	for _, item := range known {
		if nativeSourceAvailable(item.id) {
			entries = append(entries, nativeWebSourceEntry{id: item.id, name: item.name, pinned: item.pinned})
		}
	}
	for _, spec := range duanjuProviderCatalog {
		if nativeSourceAvailable(spec.ID) {
			entries = append(entries, nativeWebSourceEntry{id: spec.ID, name: spec.Name})
		}
	}
	return entries
}

// visibleSources 返回当前可达的源；探测结果缓存十分钟，首次未探完时先给出全部可用源。
func (web *nativeWebServer) visibleSources() []map[string]any {
	entries := nativeWebSourceEntries()
	web.sourceMu.Lock()
	cached := web.sourceOK
	fails := web.sourceFails
	web.sourceMu.Unlock()
	items := []map[string]any{}
	for _, entry := range entries {
		if !entry.pinned && cached != nil && !cached[entry.id] && fails[entry.id] >= 2 {
			continue
		}
		items = append(items, map[string]any{"id": entry.id, "name": entry.name})
	}
	return items
}

// refreshSourceReachability 复用引擎级巡检结果：只把"确认不可用"的源藏起来。
// 早先这里自带一套 HEAD 探活，会把接口型站源（根路径必然 404/503）误判成死源，
// 现在统一走 app_source_reachability.go 的口径。
func (web *nativeWebServer) refreshSourceReachability() {
	web.sourceMu.Lock()
	if web.sourceBusy {
		web.sourceMu.Unlock()
		return
	}
	web.sourceBusy = true
	web.sourceMu.Unlock()
	defer func() {
		web.sourceMu.Lock()
		web.sourceBusy = false
		web.sourceMu.Unlock()
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	web.engine.sweepSourceReachability(ctx)

	reachable := make(map[string]bool, len(nativeWebSourceEntries()))
	for _, entry := range nativeWebSourceEntries() {
		if web.engine.sourceUsable(entry.id) {
			reachable[entry.id] = true
		}
	}
	web.sourceMu.Lock()
	web.sourceFails = map[string]int{}
	for id := range reachable {
		if !reachable[id] {
			web.sourceFails[id] = nativeReachFailureLimit
		}
	}
	web.sourceOK, web.sourceAt = reachable, time.Now()
	web.sourceMu.Unlock()
}

// ensureSourceFreshness 在缓存过期时后台补一次探测，失败过的源有机会自动回来。
func (web *nativeWebServer) ensureSourceFreshness() {
	web.sourceMu.Lock()
	stale := web.sourceOK == nil || time.Since(web.sourceAt) > nativeWebSourceTTL
	web.sourceMu.Unlock()
	if stale {
		goSafe("web.refreshReachability", web.refreshSourceReachability)
	}
}

// sourceProbeTargets 列出一个源所有可能可用的入口：主域之外还包括镜像。
func (engine *nativeEngine) sourceProbeTargets(source string) []string {
	targets := []string{}
	if base := engine.downloader.providerBaseURL(source); base != "" {
		targets = append(targets, base)
	} else if base := engine.downloader.duanjuBaseURL(source); base != "" {
		targets = append(targets, base)
	}
	if spec, found := duanjuSourceSpecFor(source); found && spec.Kind == "maccmsApi" {
		// 采集站的根路径只有网页，真正有意义的是 ac=list 这个接口。
		if base := engine.downloader.duanjuBaseURL(source); base != "" {
			targets = append(targets, strings.TrimRight(base, "/")+"/"+maccmsAPIPath+"?ac=list")
		}
	}
	if canonicalProviderSource(source) == sourceHuangguoAI {
		for _, mirror := range huangguoAIBaseMirrors {
			targets = append(targets, mirror)
		}
	}
	seen := map[string]bool{}
	unique := targets[:0]
	for _, target := range targets {
		key := strings.TrimRight(target, "/")
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		unique = append(unique, key)
	}
	return unique
}

func (web *nativeWebServer) serveStatic(writer http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodGet && request.Method != http.MethodHead {
		writer.Header().Set("Allow", "GET, HEAD")
		http.Error(writer, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	writer.Header().Set("Cache-Control", "no-cache")
	http.FileServer(http.FS(nativeWebFiles)).ServeHTTP(writer, request)
}

func (web *nativeWebServer) serveInvoke(writer http.ResponseWriter, request *http.Request) {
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
	if !nativeWebActions[input.Action] {
		http.Error(writer, "该操作不允许通过网页访问", http.StatusForbidden)
		return
	}
	input.LAN = nil
	input.Directory = ""
	input.Settings = nativeResourceSettings{}
	input.SystemProxy = nativeSystemProxy{}
	input.JobIDs = nil
	// 网页端由浏览器播放，无法解密 CENC 加密流，强制走明文线路。
	input.WebMode = true
	cleaned, err := json.Marshal(input)
	if err != nil {
		http.Error(writer, "请求格式无效", http.StatusBadRequest)
		return
	}
	result := NativeRequest(string(cleaned))
	writer.Header().Set("Content-Type", "application/json; charset=utf-8")
	writer.Header().Set("Cache-Control", "no-store")
	_, _ = io.WriteString(writer, result)
}

func (web *nativeWebServer) serveStream(writer http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodGet && request.Method != http.MethodHead {
		writer.Header().Set("Allow", "GET, HEAD")
		http.Error(writer, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	target := strings.Trim(strings.TrimPrefix(request.URL.Path, "/api/stream/"), "/")
	parts := strings.Split(target, "/")
	if len(parts) != 2 || !nativeWebTokenPattern.MatchString(parts[0]) || !nativeWebAssetPattern.MatchString(parts[1]) {
		http.NotFound(writer, request)
		return
	}
	engine := web.engine
	engine.mu.Lock()
	stream := engine.stream
	engine.mu.Unlock()
	if stream == nil {
		http.Error(writer, "播放会话已结束", http.StatusGone)
		return
	}
	request.URL.Path = "/" + parts[0] + "/" + parts[1]
	stream.nativeServe(writer, request)
}

func (web *nativeWebServer) serveCover(writer http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodGet && request.Method != http.MethodHead {
		writer.Header().Set("Allow", "GET, HEAD")
		http.Error(writer, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	query := request.URL.Query()
	id := strings.TrimSpace(query.Get("id"))
	source := canonicalProviderSource(query.Get("source"))
	if id == "" || source == "" || !nativeSourceAvailable(source) {
		http.Error(writer, "封面参数无效", http.StatusBadRequest)
		return
	}
	drama := nativeDrama{
		ID:       id,
		Source:   source,
		SourceID: strings.TrimSpace(query.Get("sourceId")),
		Cover:    strings.TrimSpace(query.Get("cover")),
		Title:    strings.TrimSpace(query.Get("title")),
	}
	if drama.SourceID == "" {
		drama.SourceID = sourceFromDramaID(id)
	}
	engine := web.engine
	engine.mu.Lock()
	if drama.Cover == "" {
		for _, cached := range engine.catalogs[source] {
			if cached.ID == id && cached.Cover != "" {
				drama.Cover = cached.Cover
				break
			}
		}
	}
	covers := engine.covers
	engine.mu.Unlock()
	if covers == nil {
		http.NotFound(writer, request)
		return
	}
	ctx, cancel := context.WithTimeout(request.Context(), 45*time.Second)
	defer cancel()
	path, err := covers.load(ctx, drama, false)
	if err != nil {
		http.Error(writer, "封面读取失败", http.StatusBadGateway)
		return
	}
	if !nativeWebInside(engine.directory, path) {
		http.Error(writer, "封面路径无效", http.StatusBadRequest)
		return
	}
	writer.Header().Set("Cache-Control", "public, max-age=86400")
	http.ServeFile(writer, request, path)
}

func nativeWebInside(root, path string) bool {
	base, err := filepath.Abs(root)
	if err != nil {
		return false
	}
	target, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	relative, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	return relative == "." || (!strings.HasPrefix(relative, "..") && !filepath.IsAbs(relative))
}

func writeNativeWebJSON(writer http.ResponseWriter, status int, payload any) {
	body, err := json.Marshal(payload)
	if err != nil {
		http.Error(writer, "响应生成失败", http.StatusInternalServerError)
		return
	}
	writer.Header().Set("Content-Type", "application/json; charset=utf-8")
	writer.Header().Set("Cache-Control", "no-store")
	writer.WriteHeader(status)
	_, _ = writer.Write(body)
}
