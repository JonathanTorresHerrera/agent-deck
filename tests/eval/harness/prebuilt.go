package harness

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
)

// A configured shared fixture is never replaced by an in-test build on error.
// The workflow owns this directory; buildDir stays empty so package cleanup
// cannot remove a binary still used by another package.
func prebuiltAgentDeck() (string, bool, error) {
	dir, hasDir := os.LookupEnv("AGENTDECK_EVAL_FIXTURE_DIR")
	digest, hasDigest := os.LookupEnv("AGENTDECK_EVAL_FIXTURE_SHA256")
	if !hasDir && !hasDigest {
		return "", false, nil
	}
	path, err := admitPrebuiltFixture(dir, digest, os.Getenv("RUNNER_TEMP"),
		os.Getenv("GITHUB_RUN_ID"), os.Getenv("GITHUB_RUN_ATTEMPT"), os.Getenv("GITHUB_JOB"))
	return path, true, err
}

var fixtureJobPart = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)
var fixtureDigits = regexp.MustCompile(`^[0-9]+$`)
var fixtureSuffix = regexp.MustCompile(`^[a-zA-Z0-9]{6}$`)

func admitPrebuiltFixture(dir, expected, runnerTemp, runID, attempt, job string) (string, error) {
	fail := func() (string, error) { return "", errors.New("shared eval fixture admission failed") }
	want, err := hex.DecodeString(expected)
	if err != nil || len(want) != sha256.Size || expected != strings.ToLower(expected) ||
		!fixtureDigits.MatchString(runID) || !fixtureDigits.MatchString(attempt) || !fixtureJobPart.MatchString(job) {
		return fail()
	}
	prefix := "agent-deck-eval-" + runID + "-" + attempt + "-" + job + "."
	base := filepath.Base(dir)
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || !filepath.IsAbs(runnerTemp) ||
		filepath.Dir(dir) != filepath.Clean(runnerTemp) || !strings.HasPrefix(base, prefix) ||
		!fixtureSuffix.MatchString(strings.TrimPrefix(base, prefix)) {
		return fail()
	}
	canonical, err := filepath.EvalSymlinks(dir)
	if err != nil || canonical != dir {
		return fail()
	}
	directory, err := os.Lstat(dir)
	if err != nil || !directory.IsDir() || directory.Mode().Perm() != 0o700 || !fixtureOwnedByCurrentUser(directory) {
		return fail()
	}
	path := filepath.Join(dir, "agent-deck")
	// Do not follow a supplied executable symlink, even if its target hashes.
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return fail()
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o100 == 0 ||
		info.Mode().Perm()&0o022 != 0 || !fixtureOwnedByCurrentUser(info) || info.Size() <= 0 || info.Size() > 256*1024*1024 {
		return fail()
	}
	digest := sha256.New()
	n, err := io.Copy(digest, io.LimitReader(file, info.Size()+1))
	if err != nil || n != info.Size() || hex.EncodeToString(digest.Sum(nil)) != expected {
		return fail()
	}
	return path, nil
}

func fixtureOwnedByCurrentUser(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Geteuid())
}
