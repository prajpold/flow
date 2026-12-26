package host

import (
	"os"
	"os/exec"
	"runtime"
	"strconv"
)

func KeepAwake() (stop func()) {
	if runtime.GOOS != "darwin" {
		return func() {}
	}
	cmd := exec.Command("/usr/bin/caffeinate", "-i", "-w", strconv.Itoa(os.Getpid()))
	if cmd.Start() != nil {
		return func() {}
	}
	return func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}
}
