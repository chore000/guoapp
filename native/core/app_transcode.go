package core

import (
	"bufio"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ByteVC2（H.266 私有变体）无法被内置 libmpv 解码，但开源社区提供了带 bvc2 解码器的 ffmpeg。
// 这里的做法：下载原始片源 → 用该 ffmpeg 解密并转成 H.264 → 通过本机 HTTP 提供给播放器。
// 转码结果按集缓存在数据目录，二次播放直接命中。

const (
	// 转码缓存上限：不设上限时数据目录会一路涨到几个 GB（实测 117 集已占 2.7GB）。
	transcodeCacheLimitBytes = int64(6) << 30
	transcodeCacheLimitFiles = 200
	// 崩溃或被强杀时 .src / .part 不会走 defer 清理，启动时按年龄回收。
	transcodeOrphanAge = 30 * time.Minute
	// 已结束的任务记录保留时长：够前端最后一次轮询即可。
	transcodeTaskRetention = 30 * time.Minute
)

var nativeTranscodeDuration = regexp.MustCompile(`Duration:\s*(\d+):(\d+):(\d+(?:\.\d+)?)`)

// transcodeTask 是单集转码的可查询状态，供前端显示「正在转码 42%」。
type transcodeTask struct {
	mu      sync.Mutex
	state   string // queued / running / done / failed
	percent int
	message string
	updated time.Time
}

func (task *transcodeTask) snapshot() (string, int, string) {
	task.mu.Lock()
	defer task.mu.Unlock()
	return task.state, task.percent, task.message
}

func (task *transcodeTask) progress(percent int, message string) {
	task.mu.Lock()
	if percent > task.percent {
		task.percent = percent
	}
	if message == "" {
		message = "正在转码 " + strconv.Itoa(task.percent) + "%"
	}
	task.state, task.message, task.updated = "running", message, time.Now()
	task.mu.Unlock()
}

func (task *transcodeTask) finish() {
	task.mu.Lock()
	task.state, task.percent, task.message, task.updated = "done", 100, "转码完成", time.Now()
	task.mu.Unlock()
}

func (task *transcodeTask) fail(message string) {
	task.mu.Lock()
	task.state, task.message, task.updated = "failed", message, time.Now()
	task.mu.Unlock()
}

type transcodeCall struct {
	done chan struct{}
	url  string
	err  error
}

type transcodeState struct {
	mu      sync.Mutex
	base    string
	dir     string
	server  *http.Server
	pending map[string]*transcodeCall
	tasks   map[string]*transcodeTask
	// 同一时刻只跑一路 ffmpeg：bvc2 解码本身就能吃满多核，
	// 并发转码只会互相抢 CPU，连当前播放也一起拖卡。
	sem chan struct{}
}

var transcodeService transcodeState

func (d *Downloader) transcodeDir() string {
	if d.cfg.dataDir == "" {
		return ""
	}
	return filepath.Join(d.cfg.dataDir, "transcode")
}

// ensureTranscodeService 在 127.0.0.1 随机端口上提供转码缓存目录的文件服务。
func (d *Downloader) ensureTranscodeService() (string, error) {
	dir := d.transcodeDir()
	if dir == "" {
		return "", errors.New("没有可用的数据目录，无法转码")
	}
	state := &transcodeService
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.base != "" && state.dir == dir {
		return state.base, nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	if state.server != nil {
		_ = state.server.Close()
	}
	server := &http.Server{Handler: http.FileServer(http.Dir(dir))}
	goSafe("transcode.serve", func() { _ = server.Serve(listener) })
	state.server = server
	state.dir = dir
	state.base = "http://" + listener.Addr().String()
	if state.sem == nil {
		state.sem = make(chan struct{}, 1)
	}
	if state.tasks == nil {
		state.tasks = map[string]*transcodeTask{}
	}
	// 启动时回收上次异常退出留下的半成品，并压到缓存上限以内。
	state.reclaimLocked(time.Now())
	return state.base, nil
}

// bytevc2FfmpegPath 定位随包分发的 bvc2 版 ffmpeg。
func bytevc2FfmpegPath() string {
	if exe, err := os.Executable(); err == nil {
		candidate := filepath.Join(filepath.Dir(exe), "ffmpeg-bvc2.exe")
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	for _, relative := range []string{
		filepath.Join("vendor", "bytevc2", "ffmpeg.exe"),
		filepath.Join("..", "vendor", "bytevc2", "ffmpeg.exe"),
		filepath.Join("..", "..", "vendor", "bytevc2", "ffmpeg.exe"),
	} {
		if absolute, err := filepath.Abs(relative); err == nil {
			if _, err := os.Stat(absolute); err == nil {
				return absolute
			}
		}
	}
	return ""
}

// maybeTranscode 把 ByteVC2 媒体转成可播放的 H.264，其余媒体原样返回。
func (d *Downloader) maybeTranscode(ctx context.Context, videoID string, media providerMedia) (providerMedia, error) {
	if !media.Transcode {
		return media, nil
	}
	base, err := d.ensureTranscodeService()
	if err != nil {
		return providerMedia{}, err
	}
	target := filepath.Join(d.transcodeDir(), videoID+".mp4")
	if info, err := os.Stat(target); err == nil && info.Size() > 0 {
		return providerMedia{URL: base + "/" + videoID + ".mp4", Quality: media.Quality, Duration: media.Duration}, nil
	}

	state := &transcodeService
	state.mu.Lock()
	if state.pending == nil {
		state.pending = map[string]*transcodeCall{}
	}
	if state.tasks == nil {
		state.tasks = map[string]*transcodeTask{}
	}
	if call, running := state.pending[videoID]; running {
		state.mu.Unlock()
		select {
		case <-call.done:
		case <-ctx.Done():
			return providerMedia{}, ctx.Err()
		}
		if call.err != nil {
			return providerMedia{}, call.err
		}
		return providerMedia{URL: call.url, Quality: media.Quality, Duration: media.Duration}, nil
	}
	task := &transcodeTask{state: "queued", message: "正在准备高清片源", updated: time.Now()}
	state.tasks[videoID] = task
	call := &transcodeCall{done: make(chan struct{})}
	state.pending[videoID] = call
	state.mu.Unlock()

	url, err := d.runTranscode(ctx, videoID, media, base, target, task)

	state.mu.Lock()
	call.url, call.err = url, err
	if err == nil {
		task.finish()
	} else {
		task.fail(err.Error())
	}
	delete(state.pending, videoID)
	state.reclaimLocked(time.Now())
	close(call.done)
	state.mu.Unlock()
	if err != nil {
		return providerMedia{}, err
	}
	return providerMedia{URL: url, Quality: media.Quality, Duration: media.Duration}, nil
}

// transcodeProgress 查询某集的转码状态，供前端轮询显示进度。
func (d *Downloader) transcodeProgress(videoID string) (string, int, string, bool) {
	if videoID == "" {
		return "", 0, "", false
	}
	state := &transcodeService
	state.mu.Lock()
	task := state.tasks[videoID]
	base, dir := state.base, state.dir
	state.mu.Unlock()
	if task != nil {
		status, percent, message := task.snapshot()
		if status == "queued" || status == "running" || status == "failed" {
			return status, percent, message, true
		}
	}
	if dir == "" || base == "" {
		return "", 0, "", false
	}
	if info, err := os.Stat(filepath.Join(dir, videoID+".mp4")); err == nil && info.Size() > 0 {
		return "done", 100, "已就绪", true
	}
	return "", 0, "", false
}

// warmupNextEpisode 在后台把下一集也转好：ByteVC2 的解码是主要瓶颈，
// 连播时提前转码能把「切集等待」变成「秒开」。失败不影响当前播放。
//
// 预热只读缓存，不发起任何网络请求：取流额度要留给用户真正点的那一集，
// 预热多打一次接口反而会把自己推向空包。
func (d *Downloader) warmupNextEpisode(seriesID, videoID string) {
	// 稍等几秒，避开当前集刚开播时的 CPU 高峰。
	time.Sleep(5 * time.Second)
	// 已有转码任务在跑时不再叠加，避免抢当前播放的 CPU。
	state := &transcodeService
	state.mu.Lock()
	busy := len(state.pending) > 0
	state.mu.Unlock()
	if busy {
		return
	}
	entry, ok := d.hongguoCachedDetail(seriesID)
	if !ok || len(entry.Chapters) == 0 {
		return
	}
	for index, chapter := range entry.Chapters {
		if strings.TrimPrefix(chapter.VideoURL, "hongguo-cenc://") != videoID {
			continue
		}
		if index+1 >= len(entry.Chapters) {
			return
		}
		next := strings.TrimPrefix(entry.Chapters[index+1].VideoURL, "hongguo-cenc://")
		if next == "" {
			return
		}
		if _, err := os.Stat(filepath.Join(d.transcodeDir(), next+".mp4")); err == nil {
			return
		}
		media, cached := d.hongguoMediaCacheLookup(next)
		if !cached || !media.Transcode {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		_, _ = d.maybeTranscode(ctx, next, media)
		cancel()
		return
	}
}

// runTranscode 下载原始片源并用 bvc2 ffmpeg 转成 H.264，过程中把进度写进 task。
func (d *Downloader) runTranscode(ctx context.Context, videoID string, media providerMedia, base, target string, task *transcodeTask) (string, error) {
	ffmpeg := bytevc2FfmpegPath()
	if ffmpeg == "" {
		return "", errors.New("缺少 ByteVC2 转码器，请重新安装应用")
	}
	// 并发上限 1：拿到槽位前先排队，避免连点几集时多个 ffmpeg 互相抢 CPU。
	task.progress(0, "正在准备高清片源")
	select {
	case transcodeService.sem <- struct{}{}:
		defer func() { <-transcodeService.sem }()
	case <-ctx.Done():
		return "", ctx.Err()
	}

	dir := d.transcodeDir()
	source := filepath.Join(dir, videoID+".src")
	defer os.Remove(source)
	temp := target + ".part"
	defer os.Remove(temp)

	work, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()

	task.progress(0, "正在下载高清片源")
	request, err := http.NewRequestWithContext(work, http.MethodGet, media.URL, nil)
	if err != nil {
		return "", err
	}
	if media.Referer != "" {
		request.Header.Set("Referer", media.Referer)
	}
	response, err := d.doMediaRequest(request)
	if err != nil {
		return "", fmt.Errorf("下载 ByteVC2 片源失败: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK && response.StatusCode != http.StatusPartialContent {
		return "", fmt.Errorf("下载 ByteVC2 片源失败: HTTP %d", response.StatusCode)
	}
	file, err := os.Create(source)
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(file, response.Body); err != nil {
		file.Close()
		return "", err
	}
	if err := file.Close(); err != nil {
		return "", err
	}

	args := []string{"-v", "error", "-nostdin", "-y"}
	if len(media.CENCKey) == 16 {
		args = append(args, "-decryption_key", hex.EncodeToString(media.CENCKey))
	}
	// 实测瓶颈在 bvc2 解码而非编码：720p 与 1080p 耗时几乎相同。
	// 用 ultrafast 可把单集耗时从 14.4s 降到 7.5s；crf28 让体积与画质都保持可接受。
	args = append(args,
		"-i", source,
		"-c:v", "libx264", "-preset", "ultrafast", "-crf", "28",
		"-c:a", "aac", "-b:a", "96k",
		"-movflags", "+faststart",
		"-progress", "pipe:1", "-nostats",
		"-f", "mp4",
		temp,
	)
	command := exec.CommandContext(work, ffmpeg, args...)
	hideCommandWindow(command)
	stdout, err := command.StdoutPipe()
	if err != nil {
		return "", err
	}
	stderr, err := command.StderrPipe()
	if err != nil {
		return "", err
	}
	if err := command.Start(); err != nil {
		return "", fmt.Errorf("ByteVC2 转码失败: %v", err)
	}
	task.progress(1, "")
	// 进度百分比的分母：优先用 ffmpeg 自己解析出的真实时长，
	// 拿不到才退回 video_model 里的 video_duration（两者单位不一致时不会算错）。
	var totalMicros atomic.Int64
	if media.Duration > 0 {
		totalMicros.Store(media.Duration.Microseconds())
	}
	var stderrText strings.Builder
	var wait sync.WaitGroup
	wait.Add(2)
	goSafe("transcode.stderr", func() {
		defer wait.Done()
		scanner := bufio.NewScanner(stderr)
		for scanner.Scan() {
			line := scanner.Text()
			if stderrText.Len() < 4096 {
				stderrText.WriteString(line)
				stderrText.WriteString("\n")
			}
			if match := nativeTranscodeDuration.FindStringSubmatch(line); match != nil {
				hour, _ := strconv.ParseFloat(match[1], 64)
				minute, _ := strconv.ParseFloat(match[2], 64)
				second, _ := strconv.ParseFloat(match[3], 64)
				totalMicros.Store(int64((hour*3600 + minute*60 + second) * 1e6))
			}
		}
	})
	goSafe("transcode.stdout", func() {
		defer wait.Done()
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			line := scanner.Text()
			if strings.HasPrefix(line, "progress=") {
				if strings.TrimPrefix(line, "progress=") == "end" {
					task.progress(99, "")
				}
				continue
			}
			value, ok := transcodeProgressValue(line)
			total := totalMicros.Load()
			if !ok || total <= 0 {
				continue
			}
			percent := int(value.Microseconds() * 100 / total)
			if percent > 99 {
				percent = 99
			}
			if percent < 0 {
				continue
			}
			task.progress(percent, "")
		}
	})
	wait.Wait()
	if err := command.Wait(); err != nil {
		message := strings.TrimSpace(stderrText.String())
		if len(message) > 200 {
			message = message[:200]
		}
		return "", fmt.Errorf("ByteVC2 转码失败: %v %s", err, message)
	}
	if info, err := os.Stat(temp); err != nil || info.Size() == 0 {
		return "", errors.New("ByteVC2 转码产物为空，请重试")
	}
	if err := os.Rename(temp, target); err != nil {
		return "", err
	}
	return base + "/" + videoID + ".mp4", nil
}

// transcodeProgressValue 解析 ffmpeg -progress 的 out_time_us / out_time_ms（单位都是微秒）。
func transcodeProgressValue(line string) (time.Duration, bool) {
	for _, prefix := range []string{"out_time_us=", "out_time_ms="} {
		if !strings.HasPrefix(line, prefix) {
			continue
		}
		micros, err := strconv.ParseInt(strings.TrimPrefix(line, prefix), 10, 64)
		if err != nil || micros < 0 {
			return 0, false
		}
		return time.Duration(micros) * time.Microsecond, true
	}
	return 0, false
}

// reclaimLocked 回收半成品、清理过期任务并压到缓存上限。调用方需持有 transcodeService.mu。
func (state *transcodeState) reclaimLocked(now time.Time) {
	dir := state.dir
	if dir == "" {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for id, task := range state.tasks {
		if state.pending[id] != nil {
			continue
		}
		status, _, _ := task.snapshot()
		if status != "done" && status != "failed" {
			continue
		}
		task.mu.Lock()
		stale := now.Sub(task.updated) > transcodeTaskRetention
		task.mu.Unlock()
		if stale {
			delete(state.tasks, id)
		}
	}
	type cachedFile struct {
		path string
		mod  time.Time
		size int64
	}
	files := make([]cachedFile, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() {
			continue
		}
		path := filepath.Join(dir, name)
		info, infoErr := entry.Info()
		if infoErr != nil {
			continue
		}
		switch {
		case strings.HasSuffix(name, ".src") || strings.HasSuffix(name, ".part"):
			// 没有对应转码任务的半成品：上次崩溃残留，按年龄回收。
			id := strings.TrimSuffix(strings.TrimSuffix(name, ".src"), ".part")
			if state.pending[id] == nil && now.Sub(info.ModTime()) > transcodeOrphanAge {
				_ = os.Remove(path)
			}
		case strings.HasSuffix(name, ".mp4"):
			files = append(files, cachedFile{path: path, mod: info.ModTime(), size: info.Size()})
		}
	}
	total := int64(0)
	for _, file := range files {
		total += file.size
	}
	if len(files) <= transcodeCacheLimitFiles && total <= transcodeCacheLimitBytes {
		return
	}
	sort.Slice(files, func(i, j int) bool { return files[i].mod.Before(files[j].mod) })
	for _, file := range files {
		if len(files) <= transcodeCacheLimitFiles && total <= transcodeCacheLimitBytes {
			break
		}
		id := strings.TrimSuffix(filepath.Base(file.path), ".mp4")
		if state.pending[id] != nil {
			continue
		}
		// 正在播放的文件在 Windows 上删不掉，忽略错误即可，下一轮再试。
		if err := os.Remove(file.path); err != nil {
			continue
		}
		total -= file.size
	}
}
