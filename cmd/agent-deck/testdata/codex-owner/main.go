// This CI-only fixture inherits descriptors opened by its test-owned launcher.
// It has no Codex behavior and never opens files, starts children, or reads input.
package main

import "time"

func main() {
	time.Sleep(300 * time.Second)
}
