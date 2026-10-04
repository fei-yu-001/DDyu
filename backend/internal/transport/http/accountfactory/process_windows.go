//go:build windows

package accountfactory

import (
	"os/exec"
	"strconv"
	"syscall"
)

// Windows 无进程组语义；taskkill /T 按进程树终止，
// 连同注册机拉起的 Chromium 子进程一起结束。
func sysProcAttrForGroup() *syscall.SysProcAttr {
	return nil
}

func newProcessKiller(cmd *exec.Cmd) func() {
	return func() {
		if cmd.Process == nil {
			return
		}
		kill := exec.Command("taskkill", "/PID", strconv.Itoa(cmd.Process.Pid), "/T", "/F")
		kill.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		_ = kill.Run()
	}
}
