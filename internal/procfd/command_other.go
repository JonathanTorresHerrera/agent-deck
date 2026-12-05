//go:build !darwin

package procfd

func processCommand(_ int) (Command, error) {
	return Command{}, ErrUnsupported
}
