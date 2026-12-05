package procfd

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func syntheticProcArgs(executable string, argv []string, tail []byte) []byte {
	raw := make([]byte, 4)
	binary.NativeEndian.PutUint32(raw, uint32(len(argv)))
	raw = append(raw, []byte(executable)...)
	raw = append(raw, 0)
	for (len(raw)-4)%8 != 0 {
		raw = append(raw, 0)
	}
	for _, arg := range argv {
		raw = append(raw, []byte(arg)...)
		raw = append(raw, 0)
	}
	return append(raw, tail...)
}

func TestDarwinProcArgsParser(t *testing.T) {
	for _, tc := range []struct {
		name string
		argv []string
	}{
		{"native", []string{"/opt/bin/codex", "resume", "thread"}},
		{"spaces_and_quotes", []string{"/opt/Agent Tools/codex", "resume", "a 'quoted' value"}},
		{"empty_interior", []string{"codex", "-c", "", "resume"}},
		{"empty_final", []string{"codex", "resume", ""}},
		{"tabs_and_newlines", []string{"codex", "resume", "line1\nline2\tvalue"}},
		{"node", []string{"node", "/opt/Agent Tools/codex.js", "resume"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := syntheticProcArgs("/opt/real-image", tc.argv, []byte("SECRET_SYNTHETIC=not-argv\x00codex app-server\x00"))
			got, err := parseDarwinProcArgs(raw)
			if err != nil || !reflect.DeepEqual(got, tc.argv) {
				t.Fatal("intact argument boundaries or environment exclusion lost")
			}
		})
	}
}

func TestDarwinProcArgsAlignment(t *testing.T) {
	for residue := 0; residue < 8; residue++ {
		t.Run(fmt.Sprintf("residue_%d", residue), func(t *testing.T) {
			executable := "/" + strings.Repeat("x", 6+residue)
			if (len(executable)+1)%8 != residue {
				t.Fatal("invalid alignment fixture")
			}
			want := []string{"codex", "", "resume", ""}
			got, err := parseDarwinProcArgs(syntheticProcArgs(executable, want, []byte("ENV=not-argv\x00")))
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatal("exact alignment changed argument boundaries")
			}
		})
	}
}

func TestDarwinProcArgsMalformed(t *testing.T) {
	for _, mode := range []string{"short_header", "zero_count", "negative_count", "excessive_count", "relative_image", "unterminated_image", "missing_argv", "missing_argument", "unterminated_argument", "oversize", "bad_alignment_padding", "truncated_alignment", "empty_first_then_command", "empty_first_then_environment"} {
		t.Run(mode, func(t *testing.T) {
			raw := syntheticProcArgs("/opt/codex", []string{"codex", "resume"}, nil)
			switch mode {
			case "short_header":
				raw = raw[:3]
			case "zero_count":
				binary.NativeEndian.PutUint32(raw, 0)
			case "negative_count":
				binary.NativeEndian.PutUint32(raw, ^uint32(0))
			case "excessive_count":
				binary.NativeEndian.PutUint32(raw, processArgsCountLimit+1)
			case "relative_image":
				raw = syntheticProcArgs("codex", []string{"codex"}, nil)
			case "unterminated_image":
				raw = append(raw[:4], []byte("/opt/codex")...)
			case "missing_argv":
				raw = append(raw[:4], []byte("/opt/codex\x00\x00")...)
			case "missing_argument":
				raw = syntheticProcArgs("/opt/codex", []string{"codex"}, nil)
				binary.NativeEndian.PutUint32(raw, 2)
			case "unterminated_argument":
				raw = raw[:len(raw)-1]
			case "oversize":
				raw = make([]byte, processArgsLimit+1)
			case "bad_alignment_padding":
				raw[4+len("/opt/codex")+1] = 'x'
			case "truncated_alignment":
				raw = raw[:4+len("/opt/codex")+1]
			case "empty_first_then_command":
				raw = syntheticProcArgs("/opt/codex", []string{"", "codex", "resume"}, []byte("ENV=tail\x00"))
			case "empty_first_then_environment":
				raw = syntheticProcArgs("/opt/codex", []string{""}, []byte("codex\x00app-server\x00"))
			}
			got, err := parseDarwinProcArgs(raw)
			if got != nil || !errors.Is(err, ErrCommandUncertain) {
				t.Fatal("malformed native arguments acquired identity")
			}
		})
	}
}

func TestNativeCommandImageCorrelation(t *testing.T) {
	for _, mode := range []string{"stable", "space_path", "initial_error", "initial_empty", "relative", "changed", "final_error", "deleted", "argument_error", "argument_invalid"} {
		t.Run(mode, func(t *testing.T) {
			failure := errors.New("synthetic observation refused")
			imageReads, argumentReads := 0, 0
			raw := syntheticProcArgs("/opt/codex", []string{"codex", "-c", "", "resume"}, []byte("SECRET_SYNTHETIC=discard\x00"))
			got, err := readProcessCommand(func() ([]byte, error) {
				argumentReads++
				if mode == "argument_error" {
					return nil, failure
				}
				if mode == "argument_invalid" {
					binary.NativeEndian.PutUint32(raw, 0)
				}
				return raw, nil
			}, func() (string, error) {
				imageReads++
				if mode == "initial_error" || (mode == "final_error" && imageReads == 2) {
					return "", failure
				}
				if mode == "initial_empty" {
					return "", nil
				}
				if mode == "relative" {
					return "codex", nil
				}
				if mode == "changed" && imageReads == 2 {
					return "/opt/app-server-daemon/codex", nil
				}
				if mode == "deleted" {
					return "/opt/codex (deleted)", nil
				}
				if mode == "space_path" {
					return "/opt/Agent Tools/codex", nil
				}
				return "/opt/codex", nil
			})
			if mode == "stable" || mode == "space_path" {
				if err != nil || len(got.Args) != 4 || got.Args[2] != "" || !validProcessImage(got.Executable) || imageReads != 2 || argumentReads != 1 {
					t.Fatal("complete native command was not retained")
				}
			} else if !errors.Is(err, ErrCommandUncertain) || got.Executable != "" || got.Args != nil {
				t.Fatal("uncertain native command became identity")
			}
			if (mode == "initial_error" || mode == "argument_error" || mode == "final_error") && !errors.Is(err, failure) {
				t.Fatal("observation error cause lost")
			}
			if argumentReads > 0 && mode != "argument_error" && !bytes.Equal(raw, make([]byte, len(raw))) {
				t.Fatal("raw argument/environment payload retained")
			}
			if imageReads > 2 || argumentReads > 1 {
				t.Fatal("indeterminate observation retried")
			}
		})
	}
}

func TestProcessCommandRejectsInvalidPIDs(t *testing.T) {
	for _, pid := range []int{-1, 0, 1} {
		got, err := ProcessCommand(pid)
		if !errors.Is(err, ErrCommandUncertain) || got.Args != nil || got.Executable != "" {
			t.Fatal("invalid PID reached platform observation")
		}
	}
}
