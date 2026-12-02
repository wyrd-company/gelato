//go:build windows

package backend

import (
	"errors"
	"syscall"
)

// errSharingViolation is ERROR_SHARING_VIOLATION: another handle has the
// file open in a way that excludes this one.
const errSharingViolation = syscall.Errno(32)

// lockDataPathFile takes the lock of the file by opening it with no sharing,
// so that no other process, or other handle in this one, can open it until
// release closes it. ok is false when another handle has it open.
func lockDataPathFile(file string) (release func(), ok bool, err error) {
	name, err := syscall.UTF16PtrFromString(file)
	if err != nil {
		return nil, false, err
	}
	h, err := syscall.CreateFile(name, syscall.GENERIC_READ|syscall.GENERIC_WRITE, 0, nil,
		syscall.OPEN_ALWAYS, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if errors.Is(err, errSharingViolation) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return func() { _ = syscall.CloseHandle(h) }, true, nil
}
