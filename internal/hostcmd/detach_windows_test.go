package hostcmd

import (
	"os"
	"os/exec"
	"syscall"
)

const (
	processDuplicateHandle = 0x0040
	processCreateProcess   = 0x0080
)

func detach(cmd *exec.Cmd) error {
	parent, err := syscall.OpenProcess(processCreateProcess|processDuplicateHandle, false, uint32(os.Getppid()))
	if err != nil {
		return err
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{ParentProcess: parent}
	return nil
}
