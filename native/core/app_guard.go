package core

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"sync"
	"time"
)

var (
	crashOutputOnce sync.Once
	guardLogMu      sync.Mutex
	guardLogPath    string
)

// installCrashOutput 把 Go 运行时无法 recover 的致命错误（并发 map 读写、栈溢出、
// 无法恢复的 panic 等）写到数据目录 logs/go-crash.log。
// Windows GUI 进程看不到 stderr，这类错误之前只表现为进程静默退出，
// 既没有 WER 事件也没有 Dart 异常。
func installCrashOutput(directory string) {
	crashOutputOnce.Do(func() {
		debug.SetTraceback("all")
		if directory == "" {
			return
		}
		logDir := filepath.Join(directory, "logs")
		if err := os.MkdirAll(logDir, 0o700); err != nil {
			return
		}
		guardLogPath = filepath.Join(logDir, "go-guard.log")
		path := filepath.Join(logDir, "go-crash.log")
		file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return
		}
		// 运行时接管该文件描述符，这里不能关闭。
		if err := debug.SetCrashOutput(file, debug.CrashOptions{}); err != nil {
			_ = file.Close()
		}
	})
}

// runSafely 执行 fn 并拦截 panic，记录日志后返回 true。
// 用于后台 goroutine：单个后台任务崩溃只记日志，不再把整个进程带走。
func runSafely(event string, fn func()) (panicked bool) {
	defer func() {
		if recovered := recover(); recovered != nil {
			recordGuardPanic(event, recovered, debug.Stack())
			panicked = true
		}
	}()
	fn()
	return false
}

// goSafe 启动后台 goroutine，panic 只会被记录，不会终止进程。
func goSafe(event string, fn func()) {
	go func() {
		runSafely(event, fn)
	}()
}

func recordGuardPanic(event string, recovered any, stack []byte) {
	path := guardLogPath
	if path == "" {
		return
	}
	guardLogMu.Lock()
	defer guardLogMu.Unlock()
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	defer file.Close()
	_, _ = fmt.Fprintf(
		file,
		"%s panic event=%s value=%v\n%s\n",
		time.Now().Format(time.RFC3339),
		event,
		recovered,
		stack,
	)
}
