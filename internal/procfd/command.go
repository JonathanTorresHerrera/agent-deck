package procfd

import (
	"bytes"
	"encoding/binary"
	"errors"
	"path/filepath"
	"strings"
)

const (
	processArgsLimit      = 1 << 20
	processArgsCountLimit = 4096
)

// ErrCommandUncertain means a process observation cannot establish identity.
// Callers must not turn it into complete absence or PS-derived authority.
var ErrCommandUncertain = errors.New("procfd: uncertain process command")

// Command is intact argument data corroborated by the kernel executable path.
// It is not an atomic exec-generation or file-descriptor snapshot.
type Command struct {
	Executable string
	Args       []string
}

// ProcessCommand supports the native Darwin observer; other platforms refuse.
func ProcessCommand(pid int) (Command, error) {
	if pid <= 1 || pid > 1<<31-1 {
		return Command{}, commandRefusal("invalid pid")
	}
	return processCommand(pid)
}

func commandRefusal(reason string) error {
	return errors.Join(ErrCommandUncertain, errors.New("procfd: "+reason))
}

// The executable string embedded in procargs is not image authority. Only
// proc_pidpath supplies the corroborating image; both image reads must agree.
func readProcessCommand(readArgs func() ([]byte, error), readImage func() (string, error)) (Command, error) {
	before, err := readImage()
	if err != nil || !validProcessImage(before) {
		return Command{}, errors.Join(commandRefusal("initial image unavailable"), err)
	}
	raw, err := readArgs()
	if err != nil {
		return Command{}, errors.Join(commandRefusal("arguments unavailable"), err)
	}
	defer func() { clear(raw) }() // The kernel payload may contain an environment tail.
	argv, err := parseDarwinProcArgs(raw)
	if err != nil {
		return Command{}, err
	}
	after, err := readImage()
	if err != nil || !validProcessImage(after) || after != before {
		return Command{}, errors.Join(commandRefusal("image changed or unavailable"), err)
	}
	return Command{Executable: after, Args: argv}, nil
}

func validProcessImage(image string) bool {
	return filepath.IsAbs(image) && !strings.ContainsRune(image, '\x00') && !strings.HasSuffix(image, " (deleted)")
}

// Darwin KERN_PROCARGS2 starts with native argc, a terminated executable
// string, alignment NULs, then argc terminated arguments. Ignore every byte
// after those arguments; environment entries never become command arguments.
// The executable string is the path given to exec, possibly relative; it only
// delimits the frame and never supplies the image (see readProcessCommand).
func parseDarwinProcArgs(raw []byte) ([]string, error) {
	if len(raw) < 4 || len(raw) > processArgsLimit {
		return nil, commandRefusal("argument buffer size")
	}
	argc := int(binary.NativeEndian.Uint32(raw[:4]))
	if argc < 1 || argc > processArgsCountLimit {
		return nil, commandRefusal("argument count")
	}
	end := bytes.IndexByte(raw[4:], 0)
	if end < 1 {
		return nil, commandRefusal("executable string boundary")
	}
	// exec_extract_strings aligns argv to the target pointer width. Supported
	// Darwin targets are 64-bit; sysctl strips a 16-byte executable_path= prefix,
	// preserving that 8-byte alignment relative to this pathname. Skip exactly
	// the alignment bytes, never argv[0]'s empty-string terminator.
	pathEnd := 4 + end + 1
	offset := 4 + ((end + 1 + 7) &^ 7)
	if offset >= len(raw) {
		return nil, commandRefusal("missing aligned arguments")
	}
	for _, padding := range raw[pathEnd:offset] {
		if padding != 0 {
			return nil, commandRefusal("invalid argument alignment")
		}
	}
	argv := make([]string, 0, argc)
	for n := 0; n < argc; n++ {
		if offset >= len(raw) {
			return nil, commandRefusal("missing argument")
		}
		end = bytes.IndexByte(raw[offset:], 0)
		if end < 0 {
			return nil, commandRefusal("unterminated argument")
		}
		if n == 0 && end == 0 {
			return nil, commandRefusal("empty launcher")
		}
		argv = append(argv, string(raw[offset:offset+end]))
		offset += end + 1
	}
	return argv, nil
}
