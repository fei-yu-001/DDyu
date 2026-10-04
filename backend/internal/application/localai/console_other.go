//go:build !windows

package localai

import "os/exec"

func hideConsole(*exec.Cmd) {}
