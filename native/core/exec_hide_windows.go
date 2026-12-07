//go:build windows

package core

import (
	"os/exec"
	"syscall"
)

// hideCommandWindow 让子进程不创建控制台窗口：GUI 程序里调用 ffmpeg 时，
// 默认会闪出一个黑色命令框并抢走焦点，看起来像播放被暂停。
func hideCommandWindow(command *exec.Cmd) {
	if command == nil {
		return
	}
	command.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
}
