package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func dockerReviewFrame(paths []string, headers map[string][]byte) []byte {
	var result []byte
	for _, name := range paths {
		result = append(result, name...)
		result = append(result, 0)
		result = append(result, headers[name]...)
		result = append(result, 0)
	}
	return result
}

func dockerReviewHeader(id, source string) []byte {
	raw, _ := json.Marshal(map[string]any{"type": "session_meta", "payload": map[string]any{
		"id": id, "thread_source": "user", "source": source,
	}})
	return append(raw, '\n')
}

// All observations are synthetic. Separate directories model the real sandbox
// mount instead of letting a controller same-ID copy act as container evidence.
func TestCodexDockerObservedMetadataUsesContainerHome(t *testing.T) {
	for _, group := range []string{"separate_home_exec", "host_copy_must_not_exclude", "same_id_distinct_paths", "unique_and_duplicate", "failed_batch"} {
		t.Run(group, func(t *testing.T) {
			f := newSharedDaemonFixture(t)
			bound, own, other := uniqueSID(t), uniqueSID(t), uniqueSID(t)
			f.inst.CodexSessionID = bound
			f.inst.SandboxContainer = "synthetic-owned-container"
			f.inst.Sandbox = &SandboxConfig{Enabled: true}
			originalAccount, originalProject := f.inst.Account, f.inst.ProjectPath
			containerHome := t.TempDir()
			controllerOwn, controllerOther := f.rollout(t, own), f.rollout(t, other)
			require.NoError(t, os.WriteFile(controllerOwn, dockerReviewHeader(own, "exec"), 0600))
			require.NoError(t, os.WriteFile(controllerOther, dockerReviewHeader(other, "exec"), 0600))
			// Populate the same-ID cache too: neither it nor the host copy is authority.
			_, _ = codexThreadMetaForSession(other, f.home)
			base := "/root/.codex/sessions/2026/12/05/"
			ownPath := base + "rollout-2026-12-05T00-00-00-" + own + ".jsonl"
			otherPath := base + "rollout-2026-12-05T00-00-00-" + other + ".jsonl"
			otherCopy := base + "rollout-2026-12-05T00-00-01-" + other + ".jsonl"
			mapped := func(name string) string {
				require.True(t, strings.HasPrefix(name, "/root/.codex/"))
				return filepath.Join(containerHome, filepath.FromSlash(strings.TrimPrefix(name, "/root/.codex/")))
			}
			write := func(name string, raw []byte) {
				local := mapped(name)
				require.NoError(t, os.MkdirAll(filepath.Dir(local), 0700))
				require.NoError(t, os.WriteFile(local, raw, 0600))
			}
			oldRead := codexDockerMetadataOutput
			t.Cleanup(func() { codexDockerMetadataOutput = oldRead })
			var requested [][]string
			failBatch := false
			codexDockerMetadataOutput = func(ctx context.Context, container string, paths []string) ([]byte, error) {
				require.Equal(t, f.inst.SandboxContainer, container)
				deadline, ok := ctx.Deadline()
				require.True(t, ok)
				require.Positive(t, time.Until(deadline))
				require.LessOrEqual(t, time.Until(deadline), codexDockerMetadataTimeout)
				requested = append(requested, append([]string(nil), paths...))
				headers := make(map[string][]byte)
				for _, name := range paths {
					raw, err := os.ReadFile(mapped(name))
					if err == nil {
						headers[name] = raw
					}
				}
				if failBatch {
					return dockerReviewFrame(paths, headers), errors.New("synthetic partial batch")
				}
				return dockerReviewFrame(paths, headers), nil
			}
			type scenario struct {
				otherRaw   []byte
				paths      []string
				wantID     string
				conflict   bool
				fail       bool
				ownMissing bool
			}
			var cases []scenario
			switch group {
			case "separate_home_exec":
				for _, paths := range [][]string{{otherPath, ownPath}, {ownPath, otherPath}} {
					cases = append(cases, scenario{otherRaw: dockerReviewHeader(other, "exec"), paths: paths, wantID: own})
				}
				sub := []byte(fmt.Sprintf("{\"type\":\"session_meta\",\"payload\":{\"id\":%q,\"thread_source\":\"subagent\"}}\n", other))
				cases = append(cases, scenario{otherRaw: sub, paths: []string{otherPath, ownPath}, wantID: own})
			case "host_copy_must_not_exclude":
				for _, raw := range [][]byte{dockerReviewHeader(other, "cli"), nil, []byte("not flushed\n"), dockerReviewHeader("", "exec")} {
					cases = append(cases, scenario{otherRaw: raw, paths: []string{ownPath, otherPath}})
				}
				cases = append(cases, scenario{otherRaw: dockerReviewHeader(uniqueSID(t), "exec"), paths: []string{ownPath, otherPath}, conflict: true})
			case "same_id_distinct_paths":
				write(otherCopy, dockerReviewHeader(other, "cli"))
				cases = append(cases, scenario{otherRaw: dockerReviewHeader(other, "exec"), paths: []string{ownPath, otherPath, otherCopy}})
			case "unique_and_duplicate":
				cases = append(cases, scenario{paths: []string{ownPath}, wantID: own, ownMissing: true})
				// FD ownership stays a unique positive when optional exclusion metadata fails.
				cases = append(cases, scenario{paths: []string{ownPath}, wantID: own, fail: true})
				cases = append(cases, scenario{paths: []string{ownPath}, wantID: own})
				cases = append(cases, scenario{paths: []string{ownPath, ownPath}, wantID: own})
				cases = append(cases, scenario{paths: []string{ownPath + " (deleted)"}, wantID: own})
				cases = append(cases, scenario{otherRaw: dockerReviewHeader(other, "exec"), paths: []string{ownPath, otherPath + " (deleted)"}})
			case "failed_batch":
				cases = append(cases, scenario{otherRaw: dockerReviewHeader(other, "exec"), paths: []string{ownPath, otherPath}, fail: true})
			}
			for number, tc := range cases {
				if tc.ownMissing {
					write(ownPath, nil)
				} else {
					write(ownPath, dockerReviewHeader(own, "cli"))
				}
				write(otherPath, tc.otherRaw)
				files := []string{controllerOwn, controllerOther, mapped(ownPath), mapped(otherPath)}
				if group == "same_id_distinct_paths" {
					files = append(files, mapped(otherCopy))
				}
				before := make(map[string][]byte)
				identities := make(map[string]os.FileInfo)
				for _, name := range files {
					raw, err := os.ReadFile(name)
					require.NoError(t, err)
					before[name] = raw
					info, err := os.Stat(name)
					require.NoError(t, err)
					identities[name] = info
				}
				requested = nil
				failBatch = tc.fail
				got, err := f.inst.acceptedCodexSessionIDFromOutput([]byte(strings.Join(tc.paths, "\n") + "\n"))
				if tc.wantID == "" {
					require.ErrorIs(t, err, errCodexProbeAmbiguous, "scenario %d", number)
					require.Empty(t, got)
				} else {
					require.NoError(t, err, "scenario %d", number)
					require.Equal(t, tc.wantID, got)
				}
				if tc.conflict {
					require.ErrorIs(t, err, errCodexIdentityConflict)
				}
				unique := make(map[string]bool)
				var expected []string
				for _, name := range tc.paths {
					if !unique[name] && !strings.HasSuffix(name, " (deleted)") {
						expected = append(expected, name)
						unique[name] = true
					}
				}
				if len(expected) == 0 {
					require.Empty(t, requested)
				} else {
					require.Equal(t, [][]string{expected}, requested, "exactly one container batch")
				}
				require.Equal(t, bound, f.inst.CodexSessionID)
				require.Equal(t, originalAccount, f.inst.Account)
				require.Equal(t, originalProject, f.inst.ProjectPath)
				reviewAssertCodexReopen(t, f.inst, bound)
				for _, name := range files {
					raw, err := os.ReadFile(name)
					require.NoError(t, err)
					require.Equal(t, before[name], raw)
					info, err := os.Stat(name)
					require.NoError(t, err)
					require.True(t, os.SameFile(identities[name], info))
				}
			}
		})
	}
}

func TestCodexDockerMetadataFramingAndBounds(t *testing.T) {
	id := "22222222-2222-4222-8222-222222222222"
	name := "/root/.codex/sessions/2026/12/05/rollout-2026-12-05T00-00-00-" + id + ".jsonl"
	header := dockerReviewHeader(id, "exec")
	paths := []string{name}
	valid := dockerReviewFrame(paths, map[string][]byte{name: header})
	heads, err := parseCodexDockerRolloutHeaders(valid, paths)
	require.NoError(t, err)
	require.Equal(t, id, heads[name].ID)
	require.True(t, heads[name].Exec)
	for _, unknown := range [][]byte{nil, []byte("unflushed"), []byte("{\"type\":\"event\"}\n")} {
		heads, err = parseCodexDockerRolloutHeaders(dockerReviewFrame(paths, map[string][]byte{name: unknown}), paths)
		require.NoError(t, err)
		require.Empty(t, heads)
	}
	// A valid JSON prefix padded to the cap must not conceal a truncated suffix.
	capPrefix := append(append([]byte(nil), bytes.TrimSuffix(header, []byte{'\n'})...), bytes.Repeat([]byte{' '}, codexDockerMetadataHeaderLimit-len(header)+1)...)
	invalid := [][]byte{
		bytes.Repeat([]byte{0}, codexDockerMetadataOutputLimit),
		dockerReviewFrame(paths, map[string][]byte{name: capPrefix}),
		valid[:len(valid)-1],
		append(append([]byte(nil), valid...), 0),
		dockerReviewFrame([]string{name + "-different"}, map[string][]byte{name + "-different": header}),
		dockerReviewFrame(paths, map[string][]byte{name: append(append([]byte(nil), header...), header...)}),
		dockerReviewFrame(paths, map[string][]byte{name: bytes.Repeat([]byte{'x'}, codexDockerMetadataHeaderLimit+1)}),
		bytes.Repeat([]byte{'x'}, codexDockerMetadataOutputLimit+1),
	}
	for n, raw := range invalid {
		heads, err = parseCodexDockerRolloutHeaders(raw, paths)
		require.Error(t, err, "framing case %d", n)
		require.Empty(t, heads)
	}
	var bounded codexDockerMetadataBuffer
	n, err := bounded.Write(bytes.Repeat([]byte{'x'}, codexDockerMetadataOutputLimit))
	require.NoError(t, err)
	require.Equal(t, codexDockerMetadataOutputLimit, n)
	n, err = bounded.Write([]byte{'x'})
	require.Error(t, err)
	require.Zero(t, n)
	require.Equal(t, codexDockerMetadataOutputLimit, bounded.data.Len())
	_, bypass := any(&bounded).(io.ReaderFrom)
	require.False(t, bypass)
}

func TestCodexDockerMetadataRefusesUnboundedRequests(t *testing.T) {
	oldOutput := codexDockerMetadataOutput
	t.Cleanup(func() { codexDockerMetadataOutput = oldOutput })
	calls := 0
	codexDockerMetadataOutput = func(context.Context, string, []string) ([]byte, error) {
		calls++
		t.Fatal("invalid request reached Docker")
		return nil, nil
	}
	name := containerProbeOwn
	opaque := name + ";$(printf unexpected)"
	cmd := codexDockerMetadataCommand(context.Background(), "synthetic", []string{opaque})
	require.Equal(t, []string{"docker", "exec", "synthetic", "sh", "-c", codexDockerMetadataScript, "codex-rollout-heads", opaque}, cmd.Args)
	require.Equal(t, codexDockerMetadataWaitDelay, cmd.WaitDelay)
	for _, paths := range [][]string{{"relative/" + name}, {name + "\n"}, {name + " (deleted)"}, {name, name}, make([]string, codexDockerMetadataPathLimit+1)} {
		heads, err := readCodexDockerRolloutHeaders("synthetic", paths)
		require.Error(t, err)
		require.Empty(t, heads)
	}
	_, err := readCodexDockerRolloutHeaders("", []string{name})
	require.Error(t, err)
	require.Zero(t, calls)
	inst := &Instance{SandboxContainer: "synthetic"}
	var paths []string
	for n := 0; n <= codexDockerMetadataPathLimit; n++ {
		paths = append(paths, strings.Replace(name, "/sessions/", fmt.Sprintf("/sessions/%d/", n), 1))
	}
	got, err := inst.acceptedCodexSessionIDFromOutput([]byte(strings.Join(paths, "\n")))
	require.Error(t, err)
	require.Empty(t, got)
	got, err = inst.acceptedCodexSessionIDFromOutput([]byte(name + "\n" + strings.Repeat("x", 128*1024)))
	require.Error(t, err)
	require.Empty(t, got)
	require.Zero(t, calls)
}
