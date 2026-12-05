//go:build !windows

package mcpserver

import "os/exec"

func hideUpstreamCmdWindow(cmd *exec.Cmd) {}
