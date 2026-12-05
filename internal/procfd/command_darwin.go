//go:build darwin

package procfd

import (
	"bytes"
	"errors"
	"syscall"
	"unsafe"
)

const (
	commandCTLKern       = 1
	commandKernProcArgs2 = 49
	commandPIDPathMax    = 4096
)

var (
	commandSysctlFn  = commandSysctl
	commandPidpathFn = commandPidpath
)

func processCommand(pid int) (Command, error) {
	return readProcessCommand(func() ([]byte, error) {
		return readDarwinProcessArgs(pid)
	}, func() (string, error) {
		return commandPidpathFn(pid)
	})
}

func readDarwinProcessArgs(pid int) ([]byte, error) {
	// ProcessCommand validated the positive int32 PID before this conversion.
	// #nosec G115 -- bounded by the public entry point.
	mib := [3]int32{commandCTLKern, commandKernProcArgs2, int32(pid)}
	var size uintptr
	if err := commandSysctlFn(&mib[0], 3, nil, &size); err != nil {
		return nil, errors.Join(commandRefusal("argument size unavailable"), err)
	}
	if size < 4 || size > processArgsLimit {
		return nil, commandRefusal("argument size outside limit")
	}
	buffer := make([]byte, int(size))
	if err := commandSysctlFn(&mib[0], 3, unsafe.Pointer(&buffer[0]), &size); err != nil {
		clear(buffer)
		return nil, errors.Join(commandRefusal("argument read unavailable"), err)
	}
	if size < 4 || size > uintptr(len(buffer)) {
		clear(buffer)
		return nil, commandRefusal("argument read size changed")
	}
	return buffer[:int(size)], nil
}

func commandSysctl(mib *int32, count uint32, buffer unsafe.Pointer, size *uintptr) error {
	r1, _, errno := syscall_syscall6(libc_sysctl_trampoline_addr,
		uintptr(unsafe.Pointer(mib)), uintptr(count), uintptr(buffer), uintptr(unsafe.Pointer(size)), 0, 0)
	if errno != 0 {
		return errno
	}
	// #nosec G115 -- libc returns a C int; recover its signed low32 bits.
	if int32(r1) != 0 {
		return syscall.EINVAL
	}
	return nil
}

func commandPidpath(pid int) (string, error) {
	var buffer [commandPIDPathMax]byte
	r1, _, errno := syscall_syscall6(libc_proc_pidpath_trampoline_addr,
		uintptr(pid), uintptr(unsafe.Pointer(&buffer[0])), uintptr(len(buffer)), 0, 0, 0)
	// libproc returns a C int strlen, excluding the final NUL.
	// #nosec G115 -- libc returns a C int; recover its signed low32 bits.
	n := int(int32(r1))
	if errno != 0 {
		return "", errno
	}
	if n <= 0 || n >= len(buffer) || bytes.IndexByte(buffer[:n+1], 0) != n {
		return "", commandRefusal("executable path size")
	}
	return string(buffer[:n]), nil
}

// Reuse the existing Darwin libc gate; no subprocess or cgo build dependency.
//
//go:cgo_import_dynamic libc_sysctl sysctl "/usr/lib/libSystem.B.dylib"
//go:cgo_import_dynamic libc_proc_pidpath proc_pidpath "/usr/lib/libSystem.B.dylib"

var libc_sysctl_trampoline_addr uintptr
var libc_proc_pidpath_trampoline_addr uintptr
