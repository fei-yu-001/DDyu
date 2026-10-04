//go:build windows

package localai

import (
	"os/exec"
	"syscall"
)

// hideConsole 阻止 grok 子进程在无控制台的宿主（Windows 服务、计划任务）下弹出命令行窗口。
const createNoWindow = 0x08000000

func hideConsole(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
}
