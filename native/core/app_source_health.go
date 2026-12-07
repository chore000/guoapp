package core

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

type nativeHealthStep struct {
	Name       string `json:"name"`
	State      string `json:"state"`
	Message    string `json:"message"`
	Host       string `json:"host,omitempty"`
	HTTPStatus int    `json:"httpStatus,omitempty"`
	ElapsedMS  int64  `json:"elapsedMs"`
	CFRay      string `json:"cfRay,omitempty"`
}

type nativeSourceHealth struct {
	CheckedAt time.Time          `json:"checkedAt"`
	State     string             `json:"state"`
	Sample    string             `json:"sample"`
	Steps     []nativeHealthStep `json:"steps"`
}

type sourceResponseTrace struct {
	mu   sync.Mutex
	last nativeHealthStep
}

type sourceTraceKey struct{}

func observeSourceResponse(ctx context.Context, response *http.Response) {
	trace, _ := ctx.Value(sourceTraceKey{}).(*sourceResponseTrace)
	if trace == nil || response == nil {
		return
	}
	step := nativeHealthStep{HTTPStatus: response.StatusCode, CFRay: truncate(response.Header.Get("Cf-Ray"), 128)}
	if response.Request != nil && response.Request.URL != nil {
		step.Host = response.Request.URL.Hostname()
	}
	trace.mu.Lock()
	trace.last = step
	trace.mu.Unlock()
}

// errHealthSkipped 表示这一步主动跳过：不消耗取流额度，也不作为失败计入源健康。
var errHealthSkipped = errors.New("已跳过")

func (engine *nativeEngine) checkSource(ctx context.Context, source string, selected nativeDrama, playback bool) error {
	report := nativeSourceHealth{CheckedAt: time.Now(), State: "checking", Steps: []nativeHealthStep{}}
	trace := &sourceResponseTrace{}
	ctx = context.WithValue(ctx, sourceTraceKey{}, trace)
	publish := func() {
		copy := report
		copy.Steps = append([]nativeHealthStep{}, report.Steps...)
		engine.changeSourceRecord(source, func(record *nativeSourceRecord) { record.Health = &copy })
	}
	var failure error
	skipped := false
	defer func() {
		report.CheckedAt = time.Now()
		if failure != nil {
			report.State = "failed"
		} else if playback && !skipped {
			report.State = "ok"
		} else {
			report.State = "catalogOnly"
		}
		publish()
		// 手动检测的结论比探活更准确，同步刷新入口状态。
		// 但「取流被网关风控」不等于「源不可用」：这类失败不计入源健康，
		// 否则红果会仅仅因为几次空包被标成死源、排到站源列表末尾。
		if failure != nil && hongguoRiskFailure(failure) {
			engine.noteSourceOutcome(source, nil)
		} else {
			engine.noteSourceOutcome(source, failure)
		}
	}()
	run := func(name string, action func() (string, error)) bool {
		engine.changeSourceRecord(source, func(record *nativeSourceRecord) {
			record.Stage, record.Completed = name, len(report.Steps)
			record.Total = 1
			if playback {
				record.Total = 5
			}
		})
		trace.mu.Lock()
		trace.last = nativeHealthStep{}
		trace.mu.Unlock()
		start := time.Now()
		message, err := action()
		trace.mu.Lock()
		step := trace.last
		trace.mu.Unlock()
		step.Name, step.State, step.Message, step.ElapsedMS = name, "ok", message, time.Since(start).Milliseconds()
		if errors.Is(err, errHealthSkipped) {
			// 跳过不是失败：不写 failure、不参与源健康统计。
			skipped = true
			step.State, step.Message = "skipped", message
			report.Steps = append(report.Steps, step)
			publish()
			return false
		}
		if err != nil {
			failure = err
			step.State, step.Message = "failed", publicError(err).Error()
			var backoff *requestBackoff
			if errors.As(err, &backoff) {
				step.HTTPStatus, step.Host = backoff.status, backoff.host
			}
		}
		report.Steps = append(report.Steps, step)
		publish()
		return err == nil
	}
	var page nativeCatalogResult
	if !run("入口与目录", func() (string, error) {
		var err error
		page, err = engine.nativeCatalog(ctx, nativeInput{Source: source, Page: 1, Force: true})
		if err == nil && page.Warning != "" {
			err = errors.New(page.Warning)
		}
		if err == nil && len(page.Items) == 0 {
			err = errors.New("入口可达，但没有解析到有效剧集")
		}
		return fmt.Sprintf("已解析 %d 部剧", len(page.Items)), err
	}) || !playback {
		return failure
	}
	drama := selected
	if drama.ID == "" {
		drama = page.Items[0]
		for _, item := range page.Items {
			if item.VIP == nil || !*item.VIP {
				drama = item
				break
			}
		}
	}
	report.Sample = drama.Title
	var chapter Chapter
	if !run("分集目录", func() (string, error) {
		_, id, _ := splitProviderDramaID(drama.ID)
		// 红果的播放探测要真打签名取流接口，一次检测就消耗一份额度。
		// 这里只读详情缓存：没缓存就明确跳过，交给用户真正点播时再取。
		if canonicalProviderSource(source) == sourceHongguo {
			entry, ok := engine.downloader.hongguoCachedDetail(id)
			if !ok || len(entry.Chapters) == 0 {
				return "未打开过该剧详情，已跳过播放探测以免消耗取流额度", errHealthSkipped
			}
			for _, item := range entry.Chapters {
				if !item.VIP {
					chapter = item
					return fmt.Sprintf("%d 集（详情缓存），检测第 %s 集", len(entry.Chapters), item.EpisodeString(1)), nil
				}
			}
			return "", errors.New("没有可用于检测的免费分集")
		}
		_, chapters, err := engine.downloader.GetHuangguoChapters(ctx, source, id)
		if err != nil {
			return "", err
		}
		for _, item := range chapters {
			if !item.VIP {
				chapter = item
				return fmt.Sprintf("%d 集，检测第 %s 集", len(chapters), item.EpisodeString(1)), nil
			}
		}
		return "", errors.New("没有可用于检测的免费分集")
	}) {
		return failure
	}
	var media providerMedia
	var keyURL, segmentURL string
	if !run("播放地址与播放列表", func() (string, error) {
		var err error
		if canonicalProviderSource(source) == sourceHongguo {
			videoID := strings.TrimPrefix(chapter.VideoURL, "hongguo-cenc://")
			cached, ok := engine.downloader.hongguoMediaCacheLookup(videoID)
			if !ok {
				return "取流结果不在缓存中，已跳过（避免消耗取流额度）", errHealthSkipped
			}
			media = cached
			if media.Transcode {
				return "该集仅提供 H.266，播放检测需要实际转码，已跳过", errHealthSkipped
			}
			ctx = providerMediaContext(ctx, media.credentials)
			keyURL, segmentURL, err = engine.downloader.sourceProbeResources(ctx, media)
			return "已命中取流缓存", err
		}
		media, err = engine.downloader.resolveProviderMedia(ctx, Task{DramaID: drama.ID, Chapter: chapter, Index: 1})
		if err != nil {
			return "", err
		}
		ctx = providerMediaContext(ctx, media.credentials)
		keyURL, segmentURL, err = engine.downloader.sourceProbeResources(ctx, media)
		return "已取得可识别的播放地址", err
	}) {
		return failure
	}
	if !run("播放密钥", func() (string, error) {
		if len(media.CENCKey) == 16 || len(media.HLSKey) == 16 {
			return "密钥长度有效", nil
		}
		if keyURL == "" {
			return "当前媒体无需额外密钥", nil
		}
		if strings.HasPrefix(keyURL, "data:") {
			_, encoded, found := strings.Cut(keyURL, ",")
			decoded, err := base64.StdEncoding.DecodeString(encoded)
			if !found || err != nil || len(decoded) != 16 {
				return "", errors.New("内嵌密钥格式无效")
			}
			return "内嵌密钥有效", nil
		}
		body, err := engine.downloader.sourceProbeBytes(ctx, keyURL, media.Referer, true)
		if err == nil && len(body) != 16 {
			err = errors.New("返回的播放密钥不是 16 字节")
		}
		return "密钥可达且长度有效", err
	}) {
		return failure
	}
	run("媒体连接", func() (string, error) {
		body, err := engine.downloader.sourceProbeBytes(ctx, segmentURL, media.Referer, false)
		if err == nil && len(body) == 0 {
			err = errors.New("媒体服务器返回空内容")
		}
		return "已读取媒体开头；实际播放效果请在播放器确认", err
	})
	engine.changeSourceRecord(source, func(record *nativeSourceRecord) { record.Completed = len(report.Steps) })
	return failure
}

// hongguoRiskFailure 判断一次失败是否属于「取流被网关风控」，而不是源本身不可用。
// 同时看错误链与文案：取流错误在多层包装后链可能断，中文文案兜底更稳。
func hongguoRiskFailure(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, errHongguoEmptyBody) || errors.Is(err, errHongguoMediaCircuitOpen) ||
		errors.Is(err, errHongguoHostsCooling) {
		return true
	}
	text := err.Error()
	for _, marker := range []string{"网关拦截", "取流通道处于熔断期", "取流接口被网关"} {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

func (d *Downloader) sourceProbeResources(ctx context.Context, media providerMedia) (string, string, error) {
	ctx = providerMediaContext(ctx, media.credentials)
	if media.Playlist == "" {
		return "", media.URL, nil
	}
	body, address := media.Playlist, media.URL
	for depth := 0; depth < 6; depth++ {
		lines, _, master := nativeHLSSelect(strings.Split(body, "\n"), 480)
		base, err := url.Parse(address)
		if err != nil {
			return "", "", err
		}
		resolve := func(raw string) string {
			ref, err := url.Parse(strings.TrimSpace(raw))
			if err != nil {
				return ""
			}
			return base.ResolveReference(ref).String()
		}
		key, segment := "", ""
		for _, line := range lines {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "#EXT-X-KEY:") {
				attributes := nativeHLSAttributes(line)
				if attributes["METHOD"] == "AES-128" {
					key = resolve(attributes["URI"])
				} else if attributes["METHOD"] != "NONE" {
					return "", "", errors.New("当前密钥格式不支持健康检测")
				}
			}
			if line != "" && !strings.HasPrefix(line, "#") {
				segment = resolve(line)
				break
			}
		}
		if !isProviderHTTPMediaURL(segment) {
			return "", "", errors.New("播放列表缺少有效媒体地址")
		}
		if !master {
			return key, segment, nil
		}
		body, address, err = d.fetchMediaPlaylist(ctx, segment, media.Referer)
		if err != nil {
			return "", "", err
		}
	}
	return "", "", errors.New("播放列表嵌套过多")
}

func (d *Downloader) sourceProbeBytes(ctx context.Context, address, referer string, key bool) ([]byte, error) {
	if !isProviderHTTPMediaURL(address) {
		return nil, errors.New("媒体地址无效")
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Referer", referer)
	limit := int64(1024)
	if key {
		limit = 17
	} else {
		request.Header.Set("Range", "bytes=0-1023")
	}
	response, err := d.doMediaRequest(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK && response.StatusCode != http.StatusPartialContent {
		body, _ := io.ReadAll(io.LimitReader(response.Body, 64<<10))
		return nil, d.catalogResponseError(request, response, body)
	}
	contentType := strings.ToLower(response.Header.Get("Content-Type"))
	if strings.Contains(contentType, "text/html") || strings.Contains(contentType, "application/json") {
		body, _ := io.ReadAll(io.LimitReader(response.Body, 64<<10))
		if catalogResponseBlockReason(response, body) != "" {
			return nil, d.catalogResponseError(request, response, body)
		}
		return nil, errors.New("媒体接口返回了网页或错误信息")
	}
	return io.ReadAll(io.LimitReader(response.Body, limit))
}
