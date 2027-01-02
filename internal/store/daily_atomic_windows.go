package store

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"unsafe"

	"dumb-factory/internal/atomicfile"
)

const (
	fileRenameInfoEx      = 22
	renameReplaceExisting = 1
	renamePOSIXSemantics  = 2
	deleteAccess          = 0x10000
	errorInvalidFunction  = syscall.Errno(1)
	errorNotSupported     = syscall.Errno(50)
	errorInvalidParameter = syscall.Errno(87)
)

var setFileInformationByHandle = syscall.NewLazyDLL("kernel32.dll").NewProc("SetFileInformationByHandle")

func WriteSharedFileAtomic(path string, data []byte) error {
	return atomicfile.Write(path, data, replaceSharedFile)
}

func replaceSharedFile(temp, target string) error {
	err := replaceFileByHandle(temp, target)
	if errors.Is(err, errorInvalidFunction) || errors.Is(err, errorNotSupported) || errors.Is(err, errorInvalidParameter) {
		return os.Rename(temp, target)
	}
	return err
}

func replaceFileByHandle(temp, target string) error {
	target, err := filepath.Abs(target)
	if err != nil {
		return err
	}
	name, err := syscall.UTF16FromString(target)
	if err != nil {
		return err
	}
	f, err := openResumePath(temp, deleteAccess, 0)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()

	type renameInfo struct {
		Flags      uint32
		Root       syscall.Handle
		NameLength uint32
		Name       uint16
	}
	var layout renameInfo
	offset := int(unsafe.Offsetof(layout.Name))
	size := int(unsafe.Sizeof(layout)) + len(name)*2
	buffer := make([]byte, size)
	info := (*renameInfo)(unsafe.Pointer(&buffer[0]))
	info.Flags = renameReplaceExisting | renamePOSIXSemantics
	info.NameLength = uint32((len(name) - 1) * 2)
	copy(unsafe.Slice((*uint16)(unsafe.Pointer(&buffer[offset])), len(name)), name)
	result, _, err := setFileInformationByHandle.Call(f.Fd(), fileRenameInfoEx, uintptr(unsafe.Pointer(info)), uintptr(size))
	if result == 0 {
		return err
	}
	return nil
}
