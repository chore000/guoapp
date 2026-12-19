package core

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 浏览器放不了红果那种「HEVC + CENC」的高清原片，
// 这里用随包的 ffmpeg 在本机解密并转成 H.264 720p，手机就能直接看了。

const nativeWebTranscodePreset = "veryfast"
const nativeWebTranscodeCRF = "23"

var nativeWebTranscodeDuration = regexp.MustCompile(`Duration:\s*(\d+):(\d+):(\d+(?:\.\d+)?)`)

type nativeWebTranscodeTask struct {
	mu      sync.Mutex
	mode    string // transcode（重编码 720p）/ remux（仅解密重封装，保留原画）
	token   string
	source  string
	output  string
	state   string // running / done / failed
	percent int
	message string
}

func (task *nativeWebTranscodeTask) snapshot() (state string, percent int, message string) {
	task.mu.Lock()
	defer task.mu.Unlock()
	return task.state, task.percent, task.message
}

type nativeWebTranscoder struct {
	mu       sync.Mutex
	dir      string
	tasks    map[string]*nativeWebTranscodeTask
	sem      chan struct{}
	hardware int8 // 0 未探测 / 1 可用 / -1 不可用
}

func newNativeWebTranscoder(directory string) *nativeWebTranscoder {
	return &nativeWebTranscoder{
		dir:   directory,
		tasks: map[string]*nativeWebTranscodeTask{},
		// 最多两路并行：再多会把 CPU 抢满，反而拖慢播放。
		sem: make(chan struct{}, 2),
	}
}

// nativeFFmpegPath 只在应用目录里找随包的 ffmpeg，避免误用系统里的其他版本。
func nativeFFmpegPath() string {
	valid := func(candidate string) bool {
		if candidate == "" {
			return false
		}
		info, err := os.Stat(candidate)
		return err == nil && !info.IsDir() && info.Size() > 0
	}
	if custom := strings.TrimSpace(os.Getenv("ZGJ_FFMPEG")); valid(custom) {
		return custom
	}
	// 从桌面快捷方式（符号链接）启动时，os.Executable() 给的是链接路径，
	// 必须再解析一次真实路径，否则找不到跟 exe 放在一起的 ffmpeg.exe。
	if executable, err := os.Executable(); err == nil {
		candidate := filepath.Join(filepath.Dir(executable), "ffmpeg.exe")
		if valid(candidate) {
			return candidate
		}
		if resolved, linkErr := filepath.EvalSymlinks(executable); linkErr == nil {
			candidate = filepath.Join(filepath.Dir(resolved), "ffmpeg.exe")
			if valid(candidate) {
				return candidate
			}
		}
	}
	if workDir, err := os.Getwd(); err == nil {
		candidate := filepath.Join(workDir, "ffmpeg.exe")
		if valid(candidate) {
			return candidate
		}
	}
	if found, err := exec.LookPath("ffmpeg.exe"); err == nil && valid(found) {
		return found
	}
	return ""
}

// prepare 确保存在可播放的转码产物：已有成品直接返回，正在转码返回任务，否则后台开始转。
// prepareRemux 只做解密+重封装：不重编码，保留原始分辨率和画质，速度接近文件拷贝。
func (transcoder *nativeWebTranscoder) prepareRemux(plan nativePlan) (string, *nativeWebTranscodeTask, error) {
	return transcoder.prepareWith(plan, "remux")
}

func (transcoder *nativeWebTranscoder) prepare(plan nativePlan) (string, *nativeWebTranscodeTask, error) {
	return transcoder.prepareWith(plan, "transcode")
}

func (transcoder *nativeWebTranscoder) prepareWith(plan nativePlan, mode string) (output string, task *nativeWebTranscodeTask, err error) {
	if transcoder == nil {
		return "", nil, errors.New("转码服务未就绪")
	}
	if nativeFFmpegPath() == "" {
		return "", nil, errors.New("缺少 ffmpeg，无法转码高清")
	}
	prefix := "enc-"
	if mode == "remux" {
		prefix = "cpy-"
	}
	sum := sha256.Sum256([]byte(plan.URL + "\x00" + plan.Key + "\x00" + mode))
	token := prefix + hex.EncodeToString(sum[:12])
	output = filepath.Join(transcoder.dir, token+".mp4")
	if info, statErr := os.Stat(output); statErr == nil && info.Size() > 0 {
		return output, nil, nil
	}
	transcoder.mu.Lock()
	existing := transcoder.tasks[token]
	if existing != nil {
		state, _, _ := existing.snapshot()
		transcoder.mu.Unlock()
		if state == "failed" {
			transcoder.mu.Lock()
			delete(transcoder.tasks, token)
			transcoder.mu.Unlock()
			return "", nil, errors.New("上次转码失败，请重试")
		}
		return output, existing, nil
	}
	task = &nativeWebTranscodeTask{
		mode: mode, token: token, source: plan.URL, output: output, state: "running",
		message: "准备处理",
	}
	transcoder.tasks[token] = task
	transcoder.mu.Unlock()
	transcoder.cleanupLocked(40)
	go func() {
		if runSafely("webTranscode.run", func() { transcoder.run(task, plan) }) {
			task.fail("转码处理失败")
		}
	}()
	return output, task, nil
}

func (transcoder *nativeWebTranscoder) run(task *nativeWebTranscodeTask, plan nativePlan) {
	transcoder.sem <- struct{}{}
	defer func() { <-transcoder.sem }()
	ffmpeg := nativeFFmpegPath()
	if ffmpeg == "" {
		task.fail("缺少 ffmpeg")
		return
	}
	if err := os.MkdirAll(transcoder.dir, 0o755); err != nil {
		task.fail(err.Error())
		return
	}
	partial := task.output + ".part"
	args := []string{
		"-hide_banner", "-loglevel", "info", "-nostdin",
		"-decryption_key", plan.Key,
		"-i", filepath.ToSlash(plan.URL),
	}
	if task.mode == "remux" {
		// 只解密重封装：拷贝音视频流，保留原分辨率与画质，速度接近文件复制。
		args = append(args, "-c", "copy")
	} else {
		codec := []string{"-c:v", "libx264", "-preset", nativeWebTranscodePreset, "-crf", nativeWebTranscodeCRF}
		if transcoder.useHardware(ffmpeg) {
			codec = []string{"-c:v", "h264_nvenc", "-preset", "fast", "-b:v", "2.8M", "-maxrate", "4M", "-bufsize", "6M"}
		}
		args = append(args, codec...)
		args = append(args, "-vf", "scale=-2:720", "-c:a", "aac", "-b:a", "128k")
	}
	args = append(args,
		"-movflags", "+faststart",
		"-progress", "pipe:1",
		"-f", "mp4",
		"-y", filepath.ToSlash(partial),
	)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, ffmpeg, args...)
	hideCommandWindow(cmd)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		task.fail(err.Error())
		return
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		task.fail(err.Error())
		return
	}
	if err := cmd.Start(); err != nil {
		task.fail(err.Error())
		return
	}
	var durationMS int64
	var stderrText strings.Builder
	var wait sync.WaitGroup
	wait.Add(2)
	goSafe("webTranscode.stderr", func() {
		defer wait.Done()
		scanner := bufio.NewScanner(stderr)
		for scanner.Scan() {
			line := scanner.Text()
			if stderrText.Len() < 4096 {
				stderrText.WriteString(line)
				stderrText.WriteString("\n")
			}
			if durationMS == 0 {
				if match := nativeWebTranscodeDuration.FindStringSubmatch(line); match != nil {
					hour, _ := strconv.ParseFloat(match[1], 64)
					minute, _ := strconv.ParseFloat(match[2], 64)
					second, _ := strconv.ParseFloat(match[3], 64)
					durationMS = int64((hour*3600 + minute*60 + second) * 1000)
				}
			}
		}
	})
	goSafe("webTranscode.stdout", func() {
		defer wait.Done()
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			line := scanner.Text()
			if !strings.HasPrefix(line, "out_time_ms=") {
				if strings.HasPrefix(line, "progress=end") {
					task.setPercent(99)
				}
				continue
			}
			value, convErr := strconv.ParseInt(strings.TrimPrefix(line, "out_time_ms="), 10, 64)
			if convErr != nil || durationMS <= 0 {
				continue
			}
			// ffmpeg 的 out_time_ms 实际是微秒
			percent := int(float64(value) / float64(durationMS) * 100)
			if percent > 99 {
				percent = 99
			}
			task.setPercent(percent)
		}
	})
	wait.Wait()
	waitErr := cmd.Wait()
	if waitErr != nil {
		_ = os.Remove(partial)
		message := strings.TrimSpace(stderrText.String())
		if message == "" {
			message = waitErr.Error()
		}
		lines := strings.Split(message, "\n")
		if len(lines) > 3 {
			lines = lines[len(lines)-3:]
		}
		message = strings.TrimSpace(strings.Join(lines, " "))
		task.fail(message)
		return
	}
	if info, statErr := os.Stat(partial); statErr != nil || info.Size() == 0 {
		_ = os.Remove(partial)
		task.fail("转码产物为空")
		return
	}
	if err := os.Rename(partial, task.output); err != nil {
		_ = os.Remove(partial)
		task.fail("转码产物写入失败")
		return
	}
	task.finish()
}

// useHardware 探测一次能否用显卡编码（NVIDIA/AMD/Intel 都试），结果缓存，失败自动用软编。
func (transcoder *nativeWebTranscoder) useHardware(ffmpeg string) bool {
	transcoder.mu.Lock()
	cached := transcoder.hardware
	transcoder.mu.Unlock()
	if cached != 0 {
		return cached > 0
	}
	available := false
	for _, encoder := range []string{"h264_nvenc", "h264_qsv", "h264_amf"} {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		cmd := exec.CommandContext(ctx, ffmpeg, "-hide_banner", "-loglevel", "error",
			"-f", "lavfi", "-i", "testsrc=d=0.2:s=320x240:r=25",
			"-c:v", encoder, "-f", "null", "-")
		hideCommandWindow(cmd)
		err := cmd.Run()
		cancel()
		if err == nil {
			available = true
			break
		}
	}
	transcoder.mu.Lock()
	if available {
		transcoder.hardware = 1
	} else {
		transcoder.hardware = -1
	}
	transcoder.mu.Unlock()
	return available
}

func (task *nativeWebTranscodeTask) setPercent(value int) {
	task.mu.Lock()
	if value > task.percent {
		task.percent = value
	}
	task.message = "正在转码 " + strconv.Itoa(task.percent) + "%"
	task.mu.Unlock()
}

func (task *nativeWebTranscodeTask) finish() {
	task.mu.Lock()
	task.state, task.percent, task.message = "done", 100, "转码完成"
	task.mu.Unlock()
}

func (task *nativeWebTranscodeTask) fail(message string) {
	task.mu.Lock()
	task.state, task.message = "failed", message
	task.mu.Unlock()
}

// get 供前端轮询转码进度。
func (transcoder *nativeWebTranscoder) get(token string) *nativeWebTranscodeTask {
	if transcoder == nil {
		return nil
	}
	transcoder.mu.Lock()
	defer transcoder.mu.Unlock()
	return transcoder.tasks[token]
}

// preparePlayableLocal 把本地成品变成「浏览器能播」的：能直接播就原样返回，
// 需要转码就启动任务；正在转码则写好响应让前端等待。
func (web *nativeWebServer) preparePlayableLocal(engine *nativeEngine, plan nativePlan, writer http.ResponseWriter, hevc bool) (nativePlan, string) {
	if nativeWebDirectlyPlayable(plan.URL) {
		return plan, "play"
	}
	transcoder := engine.webTranscode
	if transcoder == nil {
		return nativePlan{}, "remote"
	}
	// 播放端能解 HEVC（iPhone/iPad/macOS Safari）就只解密重封装：保留 1080p 原画且只要零点几秒。
	var output string
	var task *nativeWebTranscodeTask
	var err error
	if hevc {
		output, task, err = transcoder.prepareRemux(plan)
	} else {
		output, task, err = transcoder.prepare(plan)
	}
	if err != nil {
		return nativePlan{}, "remote"
	}
	if task != nil {
		state, percent, message := task.snapshot()
		if state == "failed" {
			return nativePlan{}, "remote"
		}
		if state != "done" {
			writeNativeWebJSON(writer, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{
				"mode": "transcode", "token": task.token, "percent": percent, "message": message,
			}})
			return nativePlan{}, "wait"
		}
	}
	plan.URL, plan.Key = output, ""
	if hevc {
		// 解密后的 HEVC 原画：能解 HEVC 的播放器可以直接读，保留原始分辨率。
		plan.Hevc = true
	} else {
		plan.Quality = 720
		if !nativeWebDirectlyPlayable(plan.URL) {
			return nativePlan{}, "remote"
		}
	}
	return plan, "play"
}

// serveTranscode 返回单个转码任务的进度。
func (web *nativeWebServer) serveTranscode(writer http.ResponseWriter, request *http.Request) {
	token := strings.TrimSpace(request.URL.Query().Get("token"))
	if token == "" {
		http.Error(writer, "缺少任务编号", http.StatusBadRequest)
		return
	}
	task := web.engine.webTranscode.get(token)
	if task == nil {
		writeNativeWebJSON(writer, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"state": "missing"}})
		return
	}
	state, percent, message := task.snapshot()
	writeNativeWebJSON(writer, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{
		"token": token, "state": state, "percent": percent, "message": message,
	}})
}

// cleanupLocked 只保留最近若干集转码产物，避免缓存无限增长（正在播的文件在 Windows 上删不掉，自然跳过）。
func (transcoder *nativeWebTranscoder) cleanupLocked(limit int) {
	entries, err := os.ReadDir(transcoder.dir)
	if err != nil {
		return
	}
	type entryInfo struct {
		path string
		mod  time.Time
	}
	files := []entryInfo{}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".mp4") {
			continue
		}
		if !strings.HasPrefix(name, "enc-") && !strings.HasPrefix(name, "cpy-") {
			continue
		}
		info, infoErr := entry.Info()
		if infoErr != nil {
			continue
		}
		files = append(files, entryInfo{path: filepath.Join(transcoder.dir, name), mod: info.ModTime()})
	}
	if len(files) <= limit {
		return
	}
	sort.Slice(files, func(i, j int) bool { return files[i].mod.Before(files[j].mod) })
	for _, file := range files[:len(files)-limit] {
		_ = os.Remove(file.path)
	}
}

// prewarmWebTranscodes 消费下载完成事件：下载一落地就开始转码，
// 等用户点播时通常已经备好，感知等待从十几秒降到几乎为零。
func (engine *nativeEngine) prewarmWebTranscodes() {
	manager := engine.downloads
	if manager == nil || manager.complete == nil {
		return
	}
	for job := range manager.complete {
		if !job.Web {
			continue
		}
		goSafe("webTranscode.prewarmOne", func() { engine.prewarmWebTranscode(job) })
	}
}

func (engine *nativeEngine) prewarmWebTranscode(job nativeDownloadJob) {
	if engine.webTranscode == nil || nativeFFmpegPath() == "" {
		return
	}
	plan, _, err := engine.downloads.localWebPlan(job.Drama.ID, job.Index)
	if err != nil || !plan.Local {
		return
	}
	if nativeWebDirectlyPlayable(plan.URL) {
		return
	}
	// 先做解密重封装（零点几秒，几乎不占资源），再排重编码；
	// 这样能解 HEVC 的手机点开就是 1080p 原画，其余设备也有 720p 备着。
	_, remuxTask, remuxErr := engine.webTranscode.prepareRemux(plan)
	if remuxErr == nil && remuxTask != nil {
		waitTask(remuxTask, 90*time.Second)
	}
	_, _, _ = engine.webTranscode.prepare(plan)
}

// waitTask 等一个转码任务结束（预热时用，避免 remux 与重编码同时抢资源）。
func waitTask(task *nativeWebTranscodeTask, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		state, _, _ := task.snapshot()
		if state == "done" || state == "failed" {
			return
		}
		time.Sleep(120 * time.Millisecond)
	}
}
