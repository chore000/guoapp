//go:build !windows

package core

import "os/exec"

// hideCommandWindow 在非 Windows 平台无需处理。
func hideCommandWindow(command *exec.Cmd) {}
