package testcmd

import (
	"fmt"
	"os/exec"
	"syscall"
)

const (
	createNewConsole = 0x00000010
	ctrlCEvent       = 0
)

var (
	kernel32                 = syscall.NewLazyDLL("kernel32.dll")
	setConsoleCtrlHandler    = kernel32.NewProc("SetConsoleCtrlHandler")
	generateConsoleCtrlEvent = kernel32.NewProc("GenerateConsoleCtrlEvent")
)

func newForegroundGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNewConsole, HideWindow: true}
}

func interruptForegroundGroup() error {
	if ok, _, err := setConsoleCtrlHandler.Call(0, 0); ok == 0 {
		return fmt.Errorf("enable console interrupts: %w", err)
	}
	if ok, _, err := generateConsoleCtrlEvent.Call(ctrlCEvent, 0); ok == 0 {
		return fmt.Errorf("generate console interrupt: %w", err)
	}
	return nil
}
