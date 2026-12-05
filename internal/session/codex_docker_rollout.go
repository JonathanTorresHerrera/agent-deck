package session

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os/exec"
	"path"
	"strings"
	"time"
)

const (
	codexDockerMetadataPathLimit   = 64
	codexDockerMetadataHeaderLimit = 4 * 1024 * 1024
	codexDockerMetadataOutputLimit = 8 * 1024 * 1024
	codexDockerMetadataTimeout     = 2 * time.Second
	codexDockerMetadataWaitDelay   = 250 * time.Millisecond
)

// The observed container paths are opaque positional arguments, not shell text.
// Transport only the first bounded metadata line, never a transcript tail.
// A missing tool/read produces no usable metadata and therefore no exclusion.
const codexDockerMetadataScript = `command -v head >/dev/null 2>&1 || exit 1
for rollout in "$@"; do
	printf '%s\000' "$rollout"
	if [ -f "$rollout" ] && [ -r "$rollout" ]; then
		head -c 4194304 "$rollout" 2>/dev/null | head -n 1
	fi
	printf '\000'
done`

var codexDockerRolloutHeaders = readCodexDockerRolloutHeaders
var codexDockerMetadataOutput = runCodexDockerMetadataOutput

// This is a subsequent bounded observation of the exact named container paths,
// not an atomic snapshot of the earlier process/FD scan. A filename/header ID
// mismatch cannot establish an exclusion, and no controller-side ID cache is used.
func readCodexDockerRolloutHeaders(container string, paths []string) (map[string]codexRolloutHead, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	if strings.TrimSpace(container) == "" || len(paths) > codexDockerMetadataPathLimit {
		return nil, errors.New("codex process probe: container metadata scope unavailable")
	}
	seen := make(map[string]bool, len(paths))
	for _, name := range paths {
		if !path.IsAbs(name) || path.Clean(name) != name || strings.ContainsAny(name, "\x00\r\n") ||
			strings.HasSuffix(name, " (deleted)") || extractCodexSessionIDFromPath(name) == "" || seen[name] {
			return nil, errors.New("codex process probe: container metadata path invalid")
		}
		seen[name] = true
	}
	ctx, cancel := context.WithTimeout(context.Background(), codexDockerMetadataTimeout)
	defer cancel()
	raw, err := codexDockerMetadataOutput(ctx, container, paths)
	if err != nil || ctx.Err() != nil {
		return nil, errors.New("codex process probe: container metadata unavailable")
	}
	return parseCodexDockerRolloutHeaders(raw, paths)
}

func parseCodexDockerRolloutHeaders(raw []byte, paths []string) (map[string]codexRolloutHead, error) {
	if len(raw) > codexDockerMetadataOutputLimit || len(paths) > codexDockerMetadataPathLimit {
		return nil, errors.New("codex process probe: container metadata exceeds bound")
	}
	parts := bytes.SplitN(raw, []byte{0}, 2*len(paths)+2)
	if len(parts) != 2*len(paths)+1 || len(parts[len(parts)-1]) != 0 {
		return nil, errors.New("codex process probe: container metadata framing incomplete")
	}
	heads := make(map[string]codexRolloutHead, len(paths))
	for n, name := range paths {
		header := parts[2*n+1]
		// A cap-sized prefix may hide trailing bytes; it is not a complete head.
		if string(parts[2*n]) != name || len(header) >= codexDockerMetadataHeaderLimit ||
			bytes.Contains(bytes.TrimSuffix(header, []byte{'\n'}), []byte{'\n'}) {
			return nil, errors.New("codex process probe: container metadata framing differs")
		}
		if head, ok := parseCodexRolloutHead(header); ok {
			heads[name] = head
		}
	}
	return heads, nil
}

type codexDockerMetadataBuffer struct {
	data bytes.Buffer
}

func (b *codexDockerMetadataBuffer) Write(p []byte) (int, error) {
	if len(p) > codexDockerMetadataOutputLimit-b.data.Len() {
		return 0, errors.New("codex process probe: container metadata exceeds bound")
	}
	return b.data.Write(p)
}

func codexDockerMetadataCommand(ctx context.Context, container string, paths []string) *exec.Cmd {
	args := []string{"exec", container, "sh", "-c", codexDockerMetadataScript, "codex-rollout-heads"}
	args = append(args, paths...)
	// #nosec G204 -- Fixed command/script; exact observed paths are positional arguments.
	cmd := exec.CommandContext(ctx, "docker", args...)
	// Bound local pipe draining too. This does not prove container-side exec
	// settlement after Docker client cancellation.
	cmd.WaitDelay = codexDockerMetadataWaitDelay
	return cmd
}

func runCodexDockerMetadataOutput(ctx context.Context, container string, paths []string) ([]byte, error) {
	cmd := codexDockerMetadataCommand(ctx, container, paths)
	var output codexDockerMetadataBuffer
	cmd.Stdout = &output
	cmd.Stderr = io.Discard
	if err := cmd.Run(); err != nil {
		return nil, errors.New("codex process probe: container metadata command failed")
	}
	return output.data.Bytes(), nil
}
