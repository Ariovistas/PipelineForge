//go:build windows

package runner

import (
	"errors"
	"os/exec"
)

func setGroup(cmd *exec.Cmd) {}

func killGroup(cmd *exec.Cmd) {
	if cmd.Process != nil {
		cmd.Process.Kill()
	}
}

// Supported reports whether this host can run jobs. Jobs run inside WSL2
// or Linux; native Windows can validate and compile pipelines only.
func Supported() error {
	return errors.New("jobs run on Linux or inside WSL2; native Windows can validate and compile only")
}
