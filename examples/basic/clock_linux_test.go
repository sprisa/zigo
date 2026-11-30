package basic

import (
	"syscall"
	"unsafe"
)

func clockGettime(clock int, ts unsafe.Pointer) {
	syscall.Syscall(syscall.SYS_CLOCK_GETTIME, uintptr(clock), uintptr(ts), 0)
}
