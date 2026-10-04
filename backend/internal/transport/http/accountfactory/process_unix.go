//go:build unix

package accountfactory

import (
	"os/exec"
	"syscall"
)

// sysProcAttrForGroup 把子进程放进独立进程组，停止时整组终止，
// 避免注册机拉起的 Chromium 子进程残留。
func sysProcAttrForGroup() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}

func newProcessKiller(cmd *exec.Cmd) func() {
	return func() {
		if cmd.Process == nil {
			return
		}
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}
