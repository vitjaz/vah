//go:build !windows

package shell

import (
	"os/exec"
	"syscall"
)

func defaultBashPaths() []string {
	return []string{"/bin/bash", "/usr/bin/bash", "/usr/local/bin/bash", "/opt/homebrew/bin/bash"}
}

func setProcAttr(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func killTree(pid int) {
	// Negative pid kills the whole process group.
	_ = syscall.Kill(-pid, syscall.SIGKILL)
}
