//go:build windows

package mcpserver

import (
	"os/exec"
	"syscall"
)

func hideUpstreamCmdWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
}
