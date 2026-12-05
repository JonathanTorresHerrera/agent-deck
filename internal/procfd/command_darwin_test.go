//go:build darwin

package procfd

import (
	"errors"
	"os"
	"testing"
	"unsafe"
)

func TestDarwinCommandBoundedSysctl(t *testing.T) {
	for _, mode := range []string{"complete", "size_error", "zero", "short_size", "oversize", "read_error", "expanded", "short_read"} {
		t.Run(mode, func(t *testing.T) {
			previous := commandSysctlFn
			t.Cleanup(func() { commandSysctlFn = previous })
			fixture := syntheticProcArgs("/opt/codex", []string{"codex", "resume"}, nil)
			calls := 0
			failure := errors.New("synthetic sysctl refused")
			commandSysctlFn = func(mib *int32, count uint32, buffer unsafe.Pointer, size *uintptr) error {
				calls++
				if count != 3 || *mib != commandCTLKern || unsafe.Slice(mib, 3)[1] != commandKernProcArgs2 || unsafe.Slice(mib, 3)[2] != 123 {
					t.Fatal("unexpected process query")
				}
				if buffer == nil {
					if calls != 1 {
						t.Fatal("sizing read repeated")
					}
					switch mode {
					case "size_error":
						return failure
					case "zero":
						*size = 0
					case "short_size":
						*size = 3
					case "oversize":
						*size = processArgsLimit + 1
					default:
						*size = uintptr(len(fixture))
					}
					return nil
				}
				if calls != 2 || *size != uintptr(len(fixture)) {
					t.Fatal("payload read was not bounded by admitted size")
				}
				if mode == "read_error" {
					return failure
				}
				copy(unsafe.Slice((*byte)(buffer), int(*size)), fixture)
				if mode == "expanded" {
					*size += 1
				} else if mode == "short_read" {
					*size = 3
				}
				return nil
			}
			got, err := readDarwinProcessArgs(123)
			if mode == "complete" {
				if err != nil || len(got) != len(fixture) || calls != 2 {
					t.Fatal("complete bounded native payload refused")
				}
			} else if got != nil || !errors.Is(err, ErrCommandUncertain) {
				t.Fatal("invalid native read became a payload")
			}
			if (mode == "size_error" || mode == "read_error") && !errors.Is(err, failure) {
				t.Fatal("native read error cause lost")
			}
			if mode == "size_error" || mode == "zero" || mode == "short_size" || mode == "oversize" {
				if calls != 1 {
					t.Fatal("refused size reached payload read")
				}
			} else if calls != 2 {
				t.Fatal("payload read retried")
			}
		})
	}
}

func TestDarwinCommandLibcSmoke(t *testing.T) {
	got, err := ProcessCommand(os.Getpid())
	if err != nil || !validProcessImage(got.Executable) || len(got.Args) == 0 || got.Args[0] == "" {
		t.Fatal("native current-process command observation failed")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal("current executable unavailable")
	}
	want, err := os.Stat(self)
	if err != nil {
		t.Fatal("current executable metadata unavailable")
	}
	actual, err := os.Stat(got.Executable)
	if err != nil || !os.SameFile(want, actual) {
		t.Fatal("native executable identity differs from current process")
	}
}
