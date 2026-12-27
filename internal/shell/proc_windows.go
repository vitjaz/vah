//go:build windows

package shell

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
)

func defaultBashPaths() []string {
	var out []string
	for _, env := range []string{"ProgramFiles", "ProgramFiles(x86)", "ProgramW6432"} {
		if base := os.Getenv(env); base != "" {
			out = append(out,
				filepath.Join(base, "Git", "bin", "bash.exe"),
				filepath.Join(base, "Git", "usr", "bin", "bash.exe"),
			)
		}
	}
	if lad := os.Getenv("LOCALAPPDATA"); lad != "" {
		out = append(out,
			filepath.Join(lad, "Programs", "Git", "bin", "bash.exe"),
			filepath.Join(lad, "Programs", "Git", "usr", "bin", "bash.exe"),
		)
	}
	return out
}

func setProcAttr(cmd *exec.Cmd) {
	// New process group so the whole tree can be killed on timeout.
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
}

func killTree(pid int) {
	_ = exec.Command("taskkill", "/F", "/T", "/PID", strconv.Itoa(pid)).Run()
}
