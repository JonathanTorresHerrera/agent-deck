//go:build !darwin

package procfd

import (
	"errors"
	"testing"
)

func TestProcessCommandUnsupportedPlatform(t *testing.T) {
	got, err := ProcessCommand(123)
	if !errors.Is(err, ErrUnsupported) || got.Executable != "" || got.Args != nil {
		t.Fatal("unsupported platform granted process identity")
	}
}
