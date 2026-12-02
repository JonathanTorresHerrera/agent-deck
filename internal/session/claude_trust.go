package session

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/atomicfile"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// PreAcceptClaudeTrust adds a `projects[parentDir].hasTrustDialogAccepted = true`
// entry to the Claude config at claudeJSONPath, preserving all existing
// top-level fields and project entries.
//
// Why this exists (#1149): multi-repo worktree parent dirs live at synthetic
// paths under ~/.agent-deck/multi-repo-worktrees/ with no .claude/ or .git
// markers, so Claude Code prompts "do you trust this directory?" on every
// launch. The trust state is keyed by the literal parentDir string in
// ~/.claude.json — pre-seeding the entry skips the prompt the same way that
// accepting it in the UI would.
//
// If claudeJSONPath does not exist, it is created with the new entry. If it
// exists but is malformed, an error is returned without touching the file. If
// the folder is already trusted, the file is not written at all.
func PreAcceptClaudeTrust(claudeJSONPath, parentDir string) error {
	return preAcceptClaudeTrust(claudeJSONPath, parentDir)
}

// preAcceptClaudeTrust is PreAcceptClaudeTrust for several folders, in one write.
func preAcceptClaudeTrust(claudeJSONPath string, dirs ...string) error {
	if claudeJSONPath == "" {
		return fmt.Errorf("claudeJSONPath is empty")
	}
	for _, dir := range dirs {
		if dir == "" {
			return fmt.Errorf("parentDir is empty")
		}
	}

	cfg := map[string]any{}
	if data, err := os.ReadFile(claudeJSONPath); err == nil {
		if len(data) > 0 {
			if err := json.Unmarshal(data, &cfg); err != nil {
				return fmt.Errorf("parse %s: %w", claudeJSONPath, err)
			}
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("read %s: %w", claudeJSONPath, err)
	}

	projects, _ := cfg["projects"].(map[string]any)
	if projects == nil {
		projects = map[string]any{}
	}
	// Log the first grant for each folder (upstream #2876): a trust grant is
	// an audit event, not a silent side effect of a launch.
	var granted []string
	for _, dir := range dirs {
		entry, _ := projects[dir].(map[string]any)
		if entry == nil {
			entry = map[string]any{}
		}
		if accepted, _ := entry["hasTrustDialogAccepted"].(bool); !accepted {
			granted = append(granted, dir)
		}
		entry["hasTrustDialogAccepted"] = true
		projects[dir] = entry
	}
	if len(granted) == 0 {
		// Every folder is already trusted. Running Claude programs write this
		// file too, and a rewrite would re-serialize their data and could lose a
		// write they make between our read and ours.
		return nil
	}
	cfg["projects"] = projects

	if err := os.MkdirAll(filepath.Dir(claudeJSONPath), 0o755); err != nil {
		return fmt.Errorf("mkdir parent of %s: %w", claudeJSONPath, err)
	}

	out, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal claude config: %w", err)
	}
	if err := atomicfile.WriteFile(claudeJSONPath, out, 0o600); err != nil {
		return fmt.Errorf("write %s: %w", claudeJSONPath, err)
	}
	for _, dir := range granted {
		logFolderTrustGranted("claude", dir, "config", claudeJSONPath)
	}
	return nil
}

// folderMount is what the kernel says about a folder: its real path, the ID of
// the mount it's on, and the mount table (mountinfo). All are empty if it can't
// tell, as on macOS.
type folderMount struct{ path, id, mounts string }

var mountIDRE = regexp.MustCompile(`(?m)^mnt_id:\s*(\d+)$`)

// readFolderMount asks the kernel about dir. It opens only a folder, so a pipe
// can't block it. Tests replace it.
var readFolderMount = func(dir string) folderMount {
	folder, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY, 0)
	if err != nil {
		return folderMount{}
	}
	defer folder.Close() // while it's open, its mount keeps its ID
	fd := strconv.FormatUint(uint64(folder.Fd()), 10)
	path, pathErr := os.Readlink("/proc/self/fd/" + fd)
	info, infoErr := os.ReadFile("/proc/self/fdinfo/" + fd)
	mounts, mountsErr := os.ReadFile("/proc/self/mountinfo")
	again, againErr := os.Readlink("/proc/self/fd/" + fd) // its mount may have moved in the meantime
	id := mountIDRE.FindSubmatch(info)
	if pathErr != nil || infoErr != nil || mountsErr != nil || againErr != nil || again != path || id == nil {
		return folderMount{}
	}
	return folderMount{path, string(id[1]), string(mounts)}
}

// folderMountLimit is how long asking the kernel about a folder may take. A
// drive that doesn't answer can block it forever, and a switch asks after it
// has stopped its session. A sleeping disk needs a few seconds. Tests change it.
var folderMountLimit = 10 * time.Second

// tmuxSeesSameMounts checks that the tmux server on this socket is in this
// process's mount namespace. In another one, such as that of a WSL terminal
// that runs as administrator, the same path can be another folder. Without a
// server, or in any doubt, the answer is no. Tests replace it.
var tmuxSeesSameMounts = func(socketName string) bool {
	server := tmuxServerPID(socketName)
	if socketName == "" && tmuxServerPID("default") != server {
		// Without a name, tmux follows $TMUX. That isn't the default server, so
		// it's unclear which one the session is on, or will start on.
		return false
	}
	pid, err := strconv.Atoi(server)
	return err == nil && sameMountNamespace("/proc", pid)
}

// tmuxServerPID returns the process ID of the tmux server on this socket, or
// "". Tests replace it.
var tmuxServerPID = func(socketName string) string {
	pid, err := tmux.OutputBounded(socketName, "display-message", "-p", "#{pid}")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(pid))
}

// sameMountNamespace checks that pid is in this process's mount namespace and
// has the same root. Chroot changes only the root, and then the same path can
// be another folder too. proc is "/proc", or a test's own folder. In any doubt,
// the answer is no.
func sameMountNamespace(proc string, pid int) bool {
	self, other := filepath.Join(proc, "self"), filepath.Join(proc, strconv.Itoa(pid))
	theirs, err := os.Readlink(filepath.Join(other, "ns", "mnt"))
	if err != nil {
		return false
	}
	ours, err := os.Readlink(filepath.Join(self, "ns", "mnt"))
	if err != nil || ours != theirs {
		return false
	}
	theirRoot, err := os.Stat(filepath.Join(other, "root"))
	if err != nil {
		return false
	}
	ourRoot, err := os.Stat(filepath.Join(self, "root"))
	return err == nil && os.SameFile(ourRoot, theirRoot)
}

var windowsDriveRE = regexp.MustCompile(`^[A-Za-z]:\\?$`)

// otherNameRE finds names that Linux allows, but that Windows reads as another
// folder or as none. For example, "a\b" is b in a, and "work." is "work". It
// also finds invalid UTF-8, which JSON would save as U+FFFD.
var otherNameRE = regexp.MustCompile(`[\x00-\x1f"*:<>?\\|\x{FFFD}]|[. ](/|$)`)

// claudeWindowsDir returns the path Windows Claude uses for dir, a folder on a
// Windows drive that WSL mounts: "D:/work" for "/mnt/d/work". on is what the
// kernel says about dir. Its name alone proves nothing: /mnt/d can also be a
// Linux disk or just a part of a drive, it can be hidden, and links can lead
// anywhere. The path would then be another folder's, so in any doubt, it
// returns "". A whole drive gives "" too, because it is the parent of every
// folder on it.
func claudeWindowsDir(dir string, on folderMount) string {
	if on.path != filepath.Clean(dir) {
		return "" // a link leads somewhere else
	}
	unescape := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	for _, line := range strings.Split(on.mounts, "\n") {
		// "<id> <parent> <device> <root> <mount point> ... - <type> <source> <options>"
		// Only a plain space separates fields. Names can hold any other kind.
		left, right, _ := strings.Cut(line, " - ")
		at, from := strings.Split(left, " "), strings.Split(right, " ")
		if len(at) < 5 || len(from) < 3 || at[0] != on.id {
			continue
		}
		// It must be WSL's own mount of a whole drive. Any other root than "/"
		// is only a part of the drive.
		source := unescape.Replace(from[1])
		wsl := from[0] == "drvfs" || from[0] == "9p" && strings.Contains(","+from[2], ",aname=drvfs;path="+source+";")
		rest, below := strings.CutPrefix(on.path, unescape.Replace(at[4])+"/")
		if !below || at[3] != "/" || !wsl || !windowsDriveRE.MatchString(source) || otherNameRE.MatchString(rest) {
			return ""
		}
		return strings.ToUpper(source[:2]) + "/" + rest
	}
	return ""
}

// trustedWindowsDir returns the Windows path of dir, a session's own folder, if
// a switch may trust it too, or "". socketName is the session's tmux socket. It
// doesn't use hostPathSpellings, which goes by the name alone. That is fine for
// finding a transcript, but not for trust.
func trustedWindowsDir(dir, socketName string) string {
	if !hostSpellingsEnabled() { // only WSL has Windows drives
		return ""
	}
	read := readFolderMount
	answer := make(chan folderMount, 1)
	go func() { answer <- read(dir) }()
	var on folderMount // stays empty if the answer takes too long
	select {
	case on = <-answer:
	case <-time.After(folderMountLimit):
	}
	path := claudeWindowsDir(dir, on)
	if path == "" || !tmuxSeesSameMounts(socketName) { // the session runs where tmux is
		return ""
	}
	return path
}

// ClaudeTrustConfigPaths lists the .claude.json files whose trust entry a
// launch of inst must seed: the root ~/.claude.json, plus the instance's own
// config dir when one is set explicitly (a seat such as claude-2, a conductor
// or a group). Claude reads trust from $CLAUDE_CONFIG_DIR/.claude.json when
// that is set, so seeding only the root left every seat launch on the prompt.
func ClaudeTrustConfigPaths(inst *Instance) []string {
	paths := []string{}
	if root := GetUserMCPRootPath(); root != "" {
		paths = append(paths, root)
	}
	if inst != nil && IsClaudeConfigDirExplicitForInstance(inst) {
		if dir := GetClaudeConfigDirForInstance(inst); dir != "" {
			seat := filepath.Join(dir, ".claude.json")
			if len(paths) == 0 || filepath.Clean(seat) != filepath.Clean(paths[0]) {
				paths = append(paths, seat)
			}
		}
	}
	return paths
}

// WriteMultiRepoParentClaudeMD writes a .claude/CLAUDE.md to parentDir telling
// Claude that this is a multi-repo session, which subdirectories contain real
// repos, how to scope commands, and @path imports for each child project's
// CLAUDE.md (front-loading full project context at session start).
//
// Why (#1149): without this hint Claude treats parentDir as a single project
// and runs build/test commands at the parent — where there is no makefile,
// no package.json, no .git — so every project-specific command fails until
// the user manually cds in. The generated file is plain markdown that Claude
// reads on session start.
func WriteMultiRepoParentClaudeMD(parentDir string, repoNames []string) error {
	if parentDir == "" {
		return fmt.Errorf("parentDir is empty")
	}
	if len(repoNames) == 0 {
		return fmt.Errorf("repoNames is empty")
	}

	claudeDir := filepath.Join(parentDir, ".claude")
	if err := os.MkdirAll(claudeDir, 0o755); err != nil {
		return fmt.Errorf("mkdir %s: %w", claudeDir, err)
	}

	var b strings.Builder
	b.WriteString("# Multi-Repo Session\n\n")
	b.WriteString("This directory is an agent-deck multi-repo worktree parent. ")
	b.WriteString("It contains one subdirectory per project repository — there is no source code at this level.\n\n")
	b.WriteString("## Repositories\n\n")
	for _, name := range repoNames {
		fmt.Fprintf(&b, "- `%s/`\n", name)
	}
	b.WriteString("\n## Command scoping\n\n")
	b.WriteString("Every Bash call must be scoped to its target project:\n\n")
	b.WriteString("- Git operations: `git -C <project-dir> <command>`\n")
	b.WriteString("- Non-git commands: `cd <project-dir> && <command>`\n")

	// @path imports for child CLAUDE.md files.
	var imports []string
	for _, name := range repoNames {
		mdPath := findChildClaudeMD(parentDir, name)
		if mdPath != "" {
			imports = append(imports, mdPath)
		}
	}
	if len(imports) > 0 {
		b.WriteString("\n## Project instructions\n\n")
		for _, imp := range imports {
			fmt.Fprintf(&b, "@%s\n", imp)
		}
	}

	mdPath := filepath.Join(claudeDir, "CLAUDE.md")
	tmp := mdPath + ".tmp"
	if err := os.WriteFile(tmp, []byte(b.String()), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, mdPath); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("rename %s: %w", mdPath, err)
	}

	// Remove legacy root-level CLAUDE.md from initial #1155 implementation.
	_ = os.Remove(filepath.Join(parentDir, "CLAUDE.md"))

	return nil
}

// findChildClaudeMD returns the relative path (from parentDir) to the child
// project's CLAUDE.md. Checks .claude/CLAUDE.md first, then root CLAUDE.md.
// Returns "" if neither exists.
func findChildClaudeMD(parentDir, repoName string) string {
	candidates := []string{
		filepath.Join(repoName, ".claude", "CLAUDE.md"),
		filepath.Join(repoName, "CLAUDE.md"),
	}
	for _, rel := range candidates {
		if _, err := os.Stat(filepath.Join(parentDir, rel)); err == nil {
			return rel
		}
	}
	return ""
}

// WriteMultiRepoParentSettings writes a .claude/settings.json to parentDir
// containing the intersection of all child projects' permissions.allow and the
// union of permissions.deny and permissions.ask.
//
// Intersection for allow ensures no command is auto-approved in the parent that
// would be unsafe in any child project. Union for deny/ask ensures safety
// boundaries from any child are always enforced.
func WriteMultiRepoParentSettings(parentDir string, repoNames []string) error {
	if parentDir == "" {
		return fmt.Errorf("parentDir is empty")
	}
	if len(repoNames) == 0 {
		return fmt.Errorf("repoNames is empty")
	}

	claudeDir := filepath.Join(parentDir, ".claude")
	if err := os.MkdirAll(claudeDir, 0o755); err != nil {
		return fmt.Errorf("mkdir %s: %w", claudeDir, err)
	}

	type permissions struct {
		Allow []string `json:"allow,omitempty"`
		Deny  []string `json:"deny,omitempty"`
		Ask   []string `json:"ask,omitempty"`
	}
	type settingsFile struct {
		Permissions *permissions `json:"permissions,omitempty"`
	}

	var allAllow []map[string]bool
	denySet := map[string]bool{}
	askSet := map[string]bool{}

	for _, name := range repoNames {
		childSettings := findChildSettings(parentDir, name)
		if childSettings == "" {
			// If any child has no settings, intersection of allow is empty.
			allAllow = append(allAllow, map[string]bool{})
			continue
		}

		data, err := os.ReadFile(childSettings)
		if err != nil {
			allAllow = append(allAllow, map[string]bool{})
			continue
		}

		var sf settingsFile
		if err := json.Unmarshal(data, &sf); err != nil || sf.Permissions == nil {
			allAllow = append(allAllow, map[string]bool{})
			continue
		}

		allowSet := map[string]bool{}
		for _, a := range sf.Permissions.Allow {
			allowSet[a] = true
		}
		allAllow = append(allAllow, allowSet)

		for _, d := range sf.Permissions.Deny {
			denySet[d] = true
		}
		for _, a := range sf.Permissions.Ask {
			askSet[a] = true
		}
	}

	// Intersection of allow: only entries present in ALL child projects.
	var allowIntersection []string
	if len(allAllow) > 0 {
		for entry := range allAllow[0] {
			inAll := true
			for i := 1; i < len(allAllow); i++ {
				if !allAllow[i][entry] {
					inAll = false
					break
				}
			}
			if inAll {
				allowIntersection = append(allowIntersection, entry)
			}
		}
	}
	sort.Strings(allowIntersection)

	var denyList []string
	for d := range denySet {
		denyList = append(denyList, d)
	}
	sort.Strings(denyList)

	var askList []string
	for a := range askSet {
		askList = append(askList, a)
	}
	sort.Strings(askList)

	// Only write if there's something to configure.
	if len(allowIntersection) == 0 && len(denyList) == 0 && len(askList) == 0 {
		return nil
	}

	sf := settingsFile{
		Permissions: &permissions{
			Allow: allowIntersection,
			Deny:  denyList,
			Ask:   askList,
		},
	}

	out, err := json.MarshalIndent(sf, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal settings: %w", err)
	}

	settingsPath := filepath.Join(claudeDir, "settings.json")
	tmp := settingsPath + ".tmp"
	if err := os.WriteFile(tmp, out, 0o644); err != nil {
		return fmt.Errorf("write %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, settingsPath); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("rename %s: %w", settingsPath, err)
	}
	return nil
}

// findChildSettings returns the absolute path to a child project's
// .claude/settings.json, or "" if it doesn't exist.
func findChildSettings(parentDir, repoName string) string {
	p := filepath.Join(parentDir, repoName, ".claude", "settings.json")
	if _, err := os.Stat(p); err == nil {
		return p
	}
	return ""
}

// ApplyMultiRepoClaudeContext is the single integration point called from
// home.go after creating a multi-repo parent dir. It pre-accepts the trust
// dialog, writes a parent .claude/CLAUDE.md describing the layout (with @path
// imports for child project instructions), and generates a .claude/settings.json
// with the intersection of allowed permissions across all child projects.
//
// Only acts when tool == "claude" AND multiRepoEnabled is true. For any other
// combination it is a no-op, leaving claudeJSONPath untouched.
//
// repoNames is the list of subdirectory names inside parentDir (one per
// repo). The caller is responsible for deriving them from the multi-repo
// worktree result (see DeduplicateDirnames + CreateMultiRepoWorktrees).
func ApplyMultiRepoClaudeContext(tool string, multiRepoEnabled bool, claudeJSONPath, parentDir string, repoNames []string) error {
	if tool != "claude" || !multiRepoEnabled {
		return nil
	}
	if err := PreAcceptClaudeTrust(claudeJSONPath, parentDir); err != nil {
		return fmt.Errorf("pre-accept trust: %w", err)
	}
	// Sort for stable output across runs (map iteration in callers).
	sorted := append([]string(nil), repoNames...)
	sort.Strings(sorted)
	if err := WriteMultiRepoParentClaudeMD(parentDir, sorted); err != nil {
		return fmt.Errorf("write parent CLAUDE.md: %w", err)
	}
	if err := WriteMultiRepoParentSettings(parentDir, sorted); err != nil {
		return fmt.Errorf("write parent settings.json: %w", err)
	}
	return nil
}
