//go:build linux && amd64

// Inactive qualification sibling. Never imported or registered by Deck.
// The only entry has fixed paths and real nativeprovider construction. Private
// controlled ports below exist for contract tests, not runtime configuration.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"strconv"
	"time"
	"unsafe"

	native "github.com/asheshgoplani/agent-deck/internal/nativeprovider"
	unix "syscall"
)

const directory = "/interop"
const owner = "11111111-1111-4111-8111-111111111111"
const session = "synthetic-native-session"
const revision = "cd30214700a69a3f6acc75ef0eb113d8ab6aaa5a"
const readyProtocol = "ops-native-app-answer-ready-v1"
const maxMetadata = 8192

// The qualifier is fixed to Linux/amd64. These narrow adapters keep the
// dependency graph in the Go standard library without broadening path/flag
// admission or losing descriptor-relative/no-follow operations.
const atSymlinkNoFollow = 0x100
const clockMonotonic = 1

func relativeComponent(name string) bool {
	if name == "" || name == "." || name == ".." || len(name) > 255 {
		return false
	}
	for _, c := range name {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func statAt(fd int, name string, result *unix.Stat_t, flags int) error {
	if fd < 0 || result == nil || flags != atSymlinkNoFollow || !relativeComponent(name) {
		return unix.EINVAL
	}
	ptr, err := unix.BytePtrFromString(name)
	if err != nil {
		return err
	}
	_, _, errno := unix.Syscall6(unix.SYS_NEWFSTATAT, uintptr(fd), uintptr(unsafe.Pointer(ptr)), uintptr(unsafe.Pointer(result)), uintptr(flags), 0, 0)
	runtime.KeepAlive(ptr)
	runtime.KeepAlive(result)
	if errno != 0 {
		return errno
	}
	return nil
}

func linkAt(from int, old string, to int, next string, flags int) error {
	if from < 0 || to < 0 || flags != 0 || !relativeComponent(old) || !relativeComponent(next) {
		return unix.EINVAL
	}
	a, err := unix.BytePtrFromString(old)
	if err != nil {
		return err
	}
	b, err := unix.BytePtrFromString(next)
	if err != nil {
		return err
	}
	_, _, errno := unix.Syscall6(unix.SYS_LINKAT, uintptr(from), uintptr(unsafe.Pointer(a)), uintptr(to), uintptr(unsafe.Pointer(b)), 0, 0)
	runtime.KeepAlive(a)
	runtime.KeepAlive(b)
	if errno != 0 {
		return errno
	}
	return nil
}

func unlinkAt(fd int, name string, flags int) error {
	if fd < 0 || flags != 0 || !relativeComponent(name) {
		return unix.EINVAL
	}
	return unix.Unlinkat(fd, name)
}

func clockGettime(clock int, result *unix.Timespec) error {
	if clock != clockMonotonic || result == nil {
		return unix.EINVAL
	}
	_, _, errno := unix.Syscall(unix.SYS_CLOCK_GETTIME, uintptr(clockMonotonic), uintptr(unsafe.Pointer(result)), 0)
	runtime.KeepAlive(result)
	if errno != 0 {
		return errno
	}
	return nil
}

var refused = errors.New("native_app_answer_proxy_refused")
var uuid = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[1-8][0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
var hash = regexp.MustCompile(`^[0-9a-f]{64}$`)
var endPattern = regexp.MustCompile(`^[1-9][0-9]{0,18}$`)
var identityPattern = regexp.MustCompile(`^[1-9][0-9]{0,19}$`)

type limits struct {
	TotalSeconds   int `json:"totalSeconds"`
	MaxConnections int `json:"maxConnections"`
	IOSeconds      int `json:"ioSeconds"`
	PayloadBytes   int `json:"payloadBytes"`
}

var fixedLimits = limits{120, 16, 5, native.MaxPayload}

type bindingRecord struct {
	Protocol                 string            `json:"protocol"`
	UID                      uint32            `json:"uid"`
	Binding                  native.Binding    `json:"binding"`
	Source                   native.Source     `json:"source"`
	SourceEpoch              string            `json:"sourceEpoch"`
	ScenarioStartMonotonicNS string            `json:"scenarioStartMonotonicNs"`
	ScenarioEndMonotonicNS   string            `json:"scenarioEndMonotonicNs"`
	TimeNamespace            namespaceIdentity `json:"timeNamespace"`
	Qualification            struct {
		BridgeRevision string `json:"bridgeRevision"`
		EvidenceSHA256 string `json:"evidenceSha256"`
	} `json:"qualification"`
}
type admission struct {
	Protocol               string            `json:"protocol"`
	NativePID              int32             `json:"nativePid"`
	UID                    uint32            `json:"uid"`
	BindingSHA256          string            `json:"bindingSha256"`
	Binding                native.Binding    `json:"binding"`
	Source                 native.Source     `json:"source"`
	ScenarioEndMonotonicNS string            `json:"scenarioEndMonotonicNs"`
	TimeNamespace          namespaceIdentity `json:"timeNamespace"`
}
type readiness struct {
	Protocol               string            `json:"protocol"`
	Status                 string            `json:"status"`
	PID                    int32             `json:"pid"`
	UID                    uint32            `json:"uid"`
	BindingSHA256          string            `json:"bindingSha256"`
	Binding                native.Binding    `json:"binding"`
	Source                 native.Source     `json:"source"`
	Incarnation            string            `json:"incarnation"`
	Epoch                  string            `json:"epoch"`
	NativeThreadID         string            `json:"nativeThreadId"`
	Limits                 limits            `json:"limits"`
	ScenarioEndMonotonicNS string            `json:"scenarioEndMonotonicNs"`
	TimeNamespace          namespaceIdentity `json:"timeNamespace"`
}
type history struct {
	Bytes                int    `json:"bytes"`
	SHA256               string `json:"sha256"`
	Reopened             bool   `json:"reopened"`
	WriterFlushed        bool   `json:"writerFlushed"`
	ExactCallAndTurn     bool   `json:"exactCallAndTurn"`
	ExactFiniteAnswer    bool   `json:"exactFiniteAnswer"`
	SavedVerifiedAnswers int    `json:"savedVerifiedAnswers"`
	SentinelPreserved    bool   `json:"sentinelPreserved"`
}
type idleRecord struct {
	Protocol               string            `json:"protocol"`
	BindingSHA256          string            `json:"bindingSha256"`
	Binding                native.Binding    `json:"binding"`
	Source                 native.Source     `json:"source"`
	Incarnation            string            `json:"incarnation"`
	Epoch                  string            `json:"epoch"`
	NativeThreadID         string            `json:"nativeThreadId"`
	ActionCommitment       string            `json:"actionCommitment"`
	Lifecycle              string            `json:"lifecycle"`
	HandlerCompletions     int               `json:"handlerCompletions"`
	AnswerAcksDropped      int               `json:"answerAcksDropped"`
	History                history           `json:"history"`
	ScenarioEndMonotonicNS string            `json:"scenarioEndMonotonicNs"`
	TimeNamespace          namespaceIdentity `json:"timeNamespace"`
}
type counts struct {
	Observe int `json:"observe"`
	Answer  int `json:"answer"`
	Receipt int `json:"receipt"`
}

func digest(raw []byte) string { sum := sha256.Sum256(raw); return hex.EncodeToString(sum[:]) }

// Reuse the real wire strict parser for UTF-8, surrogate, depth and duplicate
// checks, then require the complete typed shape, including zero-valued fields.
func decodeMetadata(raw []byte, value any) error {
	if len(raw) == 0 || len(raw) > maxMetadata {
		return refused
	}
	if _, err := native.Frame(raw); err != nil {
		return refused
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(value) != nil {
		return refused
	}
	var trailing any
	if d.Decode(&trailing) != io.EOF {
		return refused
	}
	normal, err := json.Marshal(value)
	if err != nil {
		return refused
	}
	var a, b any
	left := json.NewDecoder(bytes.NewReader(raw))
	left.UseNumber()
	right := json.NewDecoder(bytes.NewReader(normal))
	right.UseNumber()
	if left.Decode(&a) != nil || right.Decode(&b) != nil || !reflect.DeepEqual(a, b) {
		return refused
	}
	return nil
}

// Independently admitted parent origin and Rust readiness retain the same end.
// Conversion happens once: elapsed setup consumes the original scenario budget.
func scenarioEnd(value string, localBefore time.Time, sharedNow int64) (time.Time, error) {
	if !endPattern.MatchString(value) {
		return time.Time{}, refused
	}
	n, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return time.Time{}, refused
	}
	if sharedNow < 0 || n <= sharedNow {
		return time.Time{}, refused
	}
	remaining := n - sharedNow
	if remaining > int64(120*time.Second) {
		return time.Time{}, refused
	}
	return localBefore.Add(time.Duration(remaining)), nil
}

// The binding hash is independently supplied by the parent. The outer binding
// adds origin shape and end/namespace joins; inner native.Binding is unchanged.
func originalScenarioEnd(b bindingRecord, a admission, localBefore time.Time, sharedNow int64, namespace namespaceIdentity) (time.Time, error) {
	if !endPattern.MatchString(b.ScenarioStartMonotonicNS) || !endPattern.MatchString(b.ScenarioEndMonotonicNS) {
		return time.Time{}, refused
	}
	start, e := strconv.ParseInt(b.ScenarioStartMonotonicNS, 10, 64)
	if e != nil {
		return time.Time{}, refused
	}
	end, e := strconv.ParseInt(b.ScenarioEndMonotonicNS, 10, 64)
	if e != nil {
		return time.Time{}, refused
	}
	if end <= start || end-start > int64(120*time.Second) || sharedNow < start || b.ScenarioEndMonotonicNS != a.ScenarioEndMonotonicNS || !namespace.valid() || b.TimeNamespace != namespace || a.TimeNamespace != namespace {
		return time.Time{}, refused
	}
	return scenarioEnd(b.ScenarioEndMonotonicNS, localBefore, sharedNow)
}

type namespaceIdentity struct {
	Device string `json:"device"`
	Inode  string `json:"inode"`
}

func (n namespaceIdentity) valid() bool {
	for _, v := range []string{n.Device, n.Inode} {
		if !identityPattern.MatchString(v) {
			return false
		}
		if _, err := strconv.ParseUint(v, 10, 64); err != nil {
			return false
		}
	}
	return true
}

// Namespace magic links are intentionally resolved only at this fixed proc
// name. No proc contents or response-selected pathname is read or emitted.
type namespaceHandle struct {
	fd       int
	identity namespaceIdentity
}

func openNamespace() (*namespaceHandle, error) {
	fd, e := unix.Open("/proc/self/ns/time", unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if e != nil {
		return nil, refused
	}
	n := &namespaceHandle{fd: fd}
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFREG {
		return nil, n.close(refused)
	}
	n.identity = namespaceIdentity{strconv.FormatUint(st.Dev, 10), strconv.FormatUint(st.Ino, 10)}
	if !n.identity.valid() {
		return nil, n.close(refused)
	}
	return n, nil
}
func (n *namespaceHandle) check() error {
	var st unix.Stat_t
	if n.fd < 0 || unix.Fstat(n.fd, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || (namespaceIdentity{strconv.FormatUint(st.Dev, 10), strconv.FormatUint(st.Ino, 10)}) != n.identity {
		return refused
	}
	return nil
}
func (n *namespaceHandle) close(primary error) error {
	if n.fd >= 0 {
		e := unix.Close(n.fd)
		n.fd = -1
		if primary == nil && e != nil {
			primary = refused
		}
	}
	return primary
}
func sharedMonotonic() (int64, error) {
	var ts unix.Timespec
	if clockGettime(clockMonotonic, &ts) != nil || ts.Sec < 0 || ts.Nsec < 0 || ts.Nsec >= 1_000_000_000 {
		return 0, refused
	}
	const maxInt64 = int64(^uint64(0) >> 1)
	if ts.Sec > (maxInt64-ts.Nsec)/1_000_000_000 {
		return 0, refused
	}
	return ts.Sec*1_000_000_000 + ts.Nsec, nil
}

func admit(bindingRaw, admissionRaw, readyRaw []byte, uid uint32, localBefore time.Time, sharedNow int64, namespace namespaceIdentity) (readiness, time.Time, error) {
	var b bindingRecord
	var a admission
	var r readiness
	if decodeMetadata(bindingRaw, &b) != nil || decodeMetadata(admissionRaw, &a) != nil || decodeMetadata(readyRaw, &r) != nil {
		return r, time.Time{}, refused
	}
	if b.Protocol != "ops-native-app-answer-binding-v2" || b.UID != uid || b.Binding.PersonID != owner || b.Binding.DeckSessionID != session || !uuid.MatchString(b.Binding.MachineID) || b.Source.NativeRevision != revision || !hash.MatchString(b.Source.NativePatchSHA256) || !hash.MatchString(b.SourceEpoch) || !hash.MatchString(b.Qualification.EvidenceSHA256) || len(b.Qualification.BridgeRevision) != 40 {
		return r, time.Time{}, refused
	}
	for _, c := range b.Qualification.BridgeRevision {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return r, time.Time{}, refused
		}
	}
	if a.Protocol != "ops-native-app-answer-admission-v1" || a.NativePID <= 0 || a.UID != uid || a.BindingSHA256 != digest(bindingRaw) || a.Binding != b.Binding || a.Source != b.Source {
		return r, time.Time{}, refused
	}
	if r.Protocol != readyProtocol || r.Status != "ready" || r.PID != a.NativePID || r.UID != uid || r.BindingSHA256 != a.BindingSHA256 || r.Binding != a.Binding || r.Source != a.Source || !uuid.MatchString(r.Incarnation) || !uuid.MatchString(r.Epoch) || !uuid.MatchString(r.NativeThreadID) || r.Limits != fixedLimits || r.ScenarioEndMonotonicNS != a.ScenarioEndMonotonicNS || !namespace.valid() || a.TimeNamespace != namespace || r.TimeNamespace != namespace {
		return r, time.Time{}, refused
	}
	end, err := originalScenarioEnd(b, a, localBefore, sharedNow, namespace)
	return r, end, err
}

type fileStamp struct {
	Dev   uint64
	Ino   uint64
	UID   uint32
	GID   uint32
	Mode  uint32
	Links uint64
	Size  int64
	MTime unix.Timespec
	CTime unix.Timespec
}

func stamp(s unix.Stat_t) fileStamp {
	return fileStamp{s.Dev, s.Ino, s.Uid, s.Gid, s.Mode, s.Nlink, s.Size, s.Mtim, s.Ctim}
}

type captured struct {
	stamp fileStamp
	raw   []byte
}
type store struct {
	path     string
	fd       int
	root     native.FileIdentity
	rootMode uint32
	files    map[string]captured
}

func openStore(path string) (*store, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" {
		return nil, refused
	}
	for parent := filepath.Dir(path); ; parent = filepath.Dir(parent) {
		var info unix.Stat_t
		if unix.Lstat(parent, &info) != nil || info.Mode&unix.S_IFMT != unix.S_IFDIR || (info.Uid != 0 && info.Uid != uint32(os.Geteuid())) || info.Mode&0022 != 0 && !(info.Uid == 0 && info.Mode&unix.S_ISVTX != 0) {
			return nil, refused
		}
		if parent == "/" {
			break
		}
	}
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, refused
	}
	s := &store{path: path, fd: fd, files: make(map[string]captured)}
	var info unix.Stat_t
	if unix.Fstat(fd, &info) != nil || info.Mode&unix.S_IFMT != unix.S_IFDIR || info.Mode&07777 != 0700 || info.Uid != uint32(os.Geteuid()) {
		return nil, s.close(refused)
	}
	s.root = native.FileIdentity{Device: info.Dev, Inode: info.Ino, UID: info.Uid}
	s.rootMode = info.Mode
	if s.checkRoot() != nil {
		return nil, s.close(refused)
	}
	return s, nil
}
func (s *store) close(primary error) error {
	if s.fd >= 0 {
		err := unix.Close(s.fd)
		s.fd = -1
		if primary == nil && err != nil {
			primary = refused
		}
	}
	return primary
}
func (s *store) checkRoot() error {
	if s.fd < 0 {
		return refused
	}
	var held, path unix.Stat_t
	if unix.Fstat(s.fd, &held) != nil || unix.Lstat(s.path, &path) != nil {
		return refused
	}
	for _, v := range []unix.Stat_t{held, path} {
		if (native.FileIdentity{Device: v.Dev, Inode: v.Ino, UID: v.Uid}) != s.root || v.Mode != s.rootMode {
			return refused
		}
	}
	return nil
}
func (s *store) absent(name string) bool {
	var info unix.Stat_t
	return errors.Is(statAt(s.fd, name, &info, atSymlinkNoFollow), unix.ENOENT)
}
func metadataName(name string) bool {
	return name == "app-binding.json" || name == "app-native-admission.json" || name == "app-native-ready.json" || name == "app-native-idle.json" || name == "app-proxy-ready.json" || name == "app-proxy-answer.json"
}
func (s *store) read(name string) (raw []byte, err error) {
	if !metadataName(name) || s.checkRoot() != nil || !s.absent("."+name+".pending") {
		return nil, refused
	}
	fd, e := unix.Openat(s.fd, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if e != nil {
		return nil, refused
	}
	f := os.NewFile(uintptr(fd), name)
	defer func() {
		if f.Close() != nil && err == nil {
			raw = nil
			err = refused
		}
	}()
	var before, path, after unix.Stat_t
	if unix.Fstat(fd, &before) != nil || before.Mode&unix.S_IFMT != unix.S_IFREG || before.Mode&07777 != 0600 || before.Nlink != 1 || before.Uid != s.root.UID || before.Size < 1 || before.Size > maxMetadata || statAt(s.fd, name, &path, atSymlinkNoFollow) != nil || stamp(before) != stamp(path) {
		return nil, refused
	}
	raw, e = io.ReadAll(io.LimitReader(f, maxMetadata+1))
	if e != nil || len(raw) != int(before.Size) || unix.Fstat(fd, &after) != nil || stamp(before) != stamp(after) || statAt(s.fd, name, &path, atSymlinkNoFollow) != nil || stamp(before) != stamp(path) || s.checkRoot() != nil || !s.absent("."+name+".pending") {
		return nil, refused
	}
	if prior, ok := s.files[name]; ok {
		if prior.stamp != stamp(before) || !bytes.Equal(prior.raw, raw) {
			return nil, refused
		}
	} else {
		s.files[name] = captured{stamp(before), append([]byte(nil), raw...)}
	}
	return raw, nil
}
func (s *store) revalidate() error {
	if s.checkRoot() != nil {
		return refused
	}
	for name := range s.files {
		if _, err := s.read(name); err != nil {
			return err
		}
	}
	return nil
}
func (s *store) socket(name string) (native.FileIdentity, error) {
	var st unix.Stat_t
	if (name != "app-native.sock" && name != "app-proxy.sock") || s.checkRoot() != nil || statAt(s.fd, name, &st, atSymlinkNoFollow) != nil || st.Mode&unix.S_IFMT != unix.S_IFSOCK || st.Mode&07777 != 0600 || st.Nlink != 1 || st.Uid != s.root.UID {
		return native.FileIdentity{}, refused
	}
	return native.FileIdentity{Device: st.Dev, Inode: st.Ino, UID: st.Uid}, nil
}

// Only the fixed production wrapper chooses these syscalls. The private seam
// permits controlled filesystem substitutions; no CLI or record selects it.
type publicationOps struct {
	link   func(int, string, int, string, int) error
	unlink func(int, string, int) error
	sync   func(int) error
	close  func(*os.File) error
	chmod  func(*os.File, os.FileMode) error
}

func (s *store) publicationState(f *os.File, prior fileStamp, raw []byte, links uint64, end time.Time, names ...string) (fileStamp, error) {
	if s.checkRoot() != nil || !time.Now().Before(end) {
		return fileStamp{}, refused
	}
	var held, after, path unix.Stat_t
	if unix.Fstat(int(f.Fd()), &held) != nil {
		return fileStamp{}, refused
	}
	current := stamp(held)
	expected := prior
	// Link/unlink legitimately changes ctime and nlink, not the inode, contents,
	// ownership, mode, size or mtime. Within each observation the full stamp holds.
	if links != prior.Links {
		if !((prior.Links == 1 && links == 2) || (prior.Links == 2 && links == 1)) {
			return fileStamp{}, refused
		}
		expected.Links = links
		expected.CTime = current.CTime
	}
	if current != expected {
		return fileStamp{}, refused
	}
	body := make([]byte, len(raw)+1)
	n, err := f.ReadAt(body, 0)
	if n != len(raw) || !errors.Is(err, io.EOF) || !bytes.Equal(body[:n], raw) || unix.Fstat(int(f.Fd()), &after) != nil || stamp(after) != current {
		return fileStamp{}, refused
	}
	for _, name := range names {
		if statAt(s.fd, name, &path, atSymlinkNoFollow) != nil || stamp(path) != current {
			return fileStamp{}, refused
		}
	}
	if s.checkRoot() != nil || !time.Now().Before(end) {
		return fileStamp{}, refused
	}
	return current, nil
}

// Revoke only the still-retained inode created by this publication. A replaced
// pathname never grants write authority. The parent independently requires a
// successful process exit: arbitrary storage failures can prevent rollback.
func (s *store) revokePublication(f *os.File, created unix.Stat_t) error {
	if s.checkRoot() != nil {
		return refused
	}
	var held unix.Stat_t
	if unix.Fstat(int(f.Fd()), &held) != nil || held.Dev != created.Dev || held.Ino != created.Ino || held.Uid != created.Uid || held.Gid != created.Gid || held.Mode != created.Mode || held.Mode&unix.S_IFMT != unix.S_IFREG || s.checkRoot() != nil {
		return refused
	}
	// The retained descriptor selects only our created inode, including when
	// its final name was replaced. No replacement pathname grants authority.
	if f.Truncate(0) != nil || f.Sync() != nil {
		return refused
	}
	return nil
}

// This existing marker also covers errors discovered when the last created-file
// descriptor closes. Exclusive creation never changes an existing marker or a
// replaced final record, and no released inode number grants new authority.
func (s *store) retainPublicationPending(pending string) error {
	if (pending != ".app-proxy-ready.json.pending" && pending != ".app-proxy-answer.json.pending") || s.checkRoot() != nil {
		return refused
	}
	fd, err := unix.Openat(s.fd, pending, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if errors.Is(err, unix.EEXIST) {
		return nil
	}
	if err != nil {
		return refused
	}
	if unix.Close(fd) != nil || unix.Fsync(s.fd) != nil {
		return refused
	}
	return nil
}

func (s *store) publish(name string, value any, end time.Time) error {
	return s.publishWith(name, value, end, publicationOps{link: linkAt, unlink: unlinkAt, sync: unix.Fsync})
}

func (s *store) publishWith(name string, value any, end time.Time, ops publicationOps) (err error) {
	if (name != "app-proxy-ready.json" && name != "app-proxy-answer.json") || ops.link == nil || ops.unlink == nil || ops.sync == nil || s.revalidate() != nil || !time.Now().Before(end) {
		return refused
	}
	raw, e := json.Marshal(value)
	if e != nil || len(raw) == 0 || len(raw) > maxMetadata || !s.absent(name) {
		return refused
	}
	pending := "." + name + ".pending"
	fd, e := unix.Openat(s.fd, pending, unix.O_RDWR|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if e != nil {
		return refused
	}
	f := os.NewFile(uintptr(fd), pending)
	var created, written unix.Stat_t
	createdOwned := false
	closeFile := ops.close
	if closeFile == nil {
		closeFile = (*os.File).Close
	}
	defer func() {
		if err == nil && !time.Now().Before(end) {
			err = refused
		}
		if err != nil && createdOwned {
			_ = s.revokePublication(f, created)
		}
		closeErr := closeFile(f)
		if err == nil && (closeErr != nil || !time.Now().Before(end)) {
			err = refused
		}
		if err != nil && createdOwned {
			_ = s.retainPublicationPending(pending)
		}
	}()
	chmodFile := ops.chmod
	if chmodFile == nil {
		chmodFile = (*os.File).Chmod
	}
	if chmodFile(f, 0600) != nil {
		return refused
	}
	if unix.Fstat(fd, &created) != nil || created.Mode&unix.S_IFMT != unix.S_IFREG || created.Mode&07777 != 0600 || created.Nlink != 1 || created.Uid != s.root.UID || created.Size != 0 {
		return refused
	}
	createdOwned = true
	n, werr := f.Write(raw)
	serr := f.Sync()
	if werr != nil || n != len(raw) || serr != nil || unix.Fstat(fd, &written) != nil || written.Dev != created.Dev || written.Ino != created.Ino || written.Uid != created.Uid || written.Gid != created.Gid || written.Mode != created.Mode || written.Nlink != 1 || written.Size != int64(len(raw)) || s.revalidate() != nil || !time.Now().Before(end) {
		return refused
	}
	state, e := s.publicationState(f, stamp(written), raw, 1, end, pending)
	if e != nil {
		return e
	}
	if ops.link(s.fd, pending, s.fd, name, 0) != nil || ops.sync(s.fd) != nil {
		return refused
	}
	state, e = s.publicationState(f, state, raw, 2, end, pending, name)
	if e != nil {
		return e
	}
	// Retain the created descriptor until publication and readback settle. The
	// pending link is removed only after observing both names on that exact inode.
	// These pathname checks do not exclude a hostile concurrent writer.
	if ops.unlink(s.fd, pending, 0) != nil || ops.sync(s.fd) != nil || !s.absent(pending) {
		return refused
	}
	state, e = s.publicationState(f, state, raw, 1, end, name)
	if e != nil {
		return e
	}
	if s.revalidate() != nil {
		return refused
	}
	readback, e := s.read(name)
	if e != nil || !bytes.Equal(raw, readback) || s.files[name].stamp != state {
		return refused
	}
	if _, e = s.publicationState(f, state, raw, 1, end, name); e != nil {
		return e
	}
	return nil
}

type exchangeFunc func(context.Context, native.Request, *native.Request) (native.Response, error)
type scenario struct {
	ready          readiness
	end            time.Time
	now            func() time.Time
	counts         counts
	connections    int
	prompt         *native.Observation
	original       *native.Request
	commitment     string
	uncertain      bool
	recovered      *native.Receipt
	failed         bool
	sharedEnd      int64
	sharedLast     int64
	sharedClock    func() (int64, error)
	namespaceCheck func() error
}

func (s *scenario) fence(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !s.now().Before(s.end) || s.sharedClock == nil || s.namespaceCheck == nil || s.namespaceCheck() != nil {
		return refused
	}
	now, err := s.sharedClock()
	if err != nil || now < s.sharedLast || now < 0 || now >= s.sharedEnd {
		return refused
	}
	s.sharedLast = now
	return nil
}
func (s *scenario) activeSharedEnd() int64 {
	if s.sharedEnd-s.sharedLast <= int64(5*time.Second) {
		return s.sharedEnd
	}
	return s.sharedLast + int64(5*time.Second)
}

// Capture the local clock before the shared fence. A delay after either sample
// consumes the same window instead of starting a fresh local five-second budget.
func (s *scenario) activeDeadline(ctx context.Context) (time.Time, int64, error) {
	localBefore := s.now()
	if err := s.fence(ctx); err != nil {
		return time.Time{}, 0, err
	}
	cutoff := s.activeSharedEnd()
	deadline := localBefore.Add(time.Duration(cutoff - s.sharedLast))
	if s.end.Before(deadline) {
		deadline = s.end
	}
	return deadline, cutoff, nil
}

// The listener's owned File duplicate provides RawConn.Read readiness; the
// listener itself only supports RawConn.Control. Each nonblocking attempt gets
// its own pre-accept samples. A failed attempt cannot start the next connection's
// budget, and descriptor conversion cannot renew a successful attempt's cutoff.
type acceptOps struct {
	accept  func(int, int) (int, unix.Sockaddr, error)
	convert func(*os.File) (net.Conn, error)
	close   func(*os.File) error
}

func (s *scenario) acceptConnection(ctx context.Context, read func(func(uintptr) bool) error, ops acceptOps) (conn *net.UnixConn, end time.Time, cutoff int64, err error) {
	if read == nil || ops.accept == nil || ops.convert == nil || ops.close == nil {
		return nil, time.Time{}, 0, refused
	}
	accepted := -1
	readErr := read(func(fd uintptr) bool {
		for {
			end, cutoff, err = s.activeDeadline(ctx)
			if err != nil {
				return true
			}
			next, _, acceptErr := ops.accept(int(fd), unix.SOCK_NONBLOCK|unix.SOCK_CLOEXEC)
			if acceptErr == unix.EAGAIN || acceptErr == unix.EINTR {
				end, cutoff = time.Time{}, 0
				if acceptErr == unix.EINTR {
					// Like net's accept loop, retry interrupted attempts without
					// waiting for a new readiness edge; take fresh clock samples.
					continue
				}
				return false
			}
			if acceptErr != nil || next < 0 {
				err = errors.Join(refused, acceptErr)
			} else {
				accepted = next
			}
			return true
		}
	})
	if accepted < 0 {
		return nil, time.Time{}, 0, errors.Join(refused, err, readErr)
	}
	// Only a descriptor returned by this invocation's successful Accept4 is
	// owned here. FileConn duplicates it; no borrowed listener FD is closed.
	file := os.NewFile(uintptr(accepted), "native-app-answer-accepted")
	if file == nil {
		return nil, time.Time{}, 0, errors.Join(refused, unix.Close(accepted))
	}
	var converted net.Conn
	defer func() {
		if closeErr := ops.close(file); closeErr != nil {
			err = errors.Join(refused, err, closeErr)
		}
		if err != nil {
			if converted != nil {
				err = errors.Join(err, converted.Close())
			}
			conn, end, cutoff = nil, time.Time{}, 0
		}
	}()
	if err != nil || readErr != nil {
		return nil, time.Time{}, 0, errors.Join(refused, err, readErr)
	}
	converted, err = ops.convert(file)
	if err != nil || converted == nil {
		return nil, time.Time{}, 0, errors.Join(refused, err)
	}
	var ok bool
	conn, ok = converted.(*net.UnixConn)
	if !ok || s.fence(ctx) != nil || !s.now().Before(end) || s.sharedLast >= cutoff {
		return nil, time.Time{}, 0, refused
	}
	return conn, end, cutoff, nil
}

func encode(response native.Response, request native.Request, source native.Source, original *native.Request) ([]byte, error) {
	v := map[string]any{"protocol": response.Protocol, "operation": response.Operation, "requestKey": response.RequestKey, "binding": response.Binding, "incarnation": response.Incarnation, "epoch": response.Epoch, "status": response.Status}
	switch response.Status {
	case "observed":
		v["nativeRevision"] = response.NativeRevision
		v["nativePatchSha256"] = response.NativePatchSHA256
		v["prompt"] = response.Prompt
		v["lifecycle"] = response.Lifecycle
	case "receipt":
		v["receipt"] = response.Receipt
	case "refused":
		v["code"] = response.Code
	default:
		return nil, refused
	}
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	if encoder.Encode(v) != nil {
		return nil, refused
	}
	// Encode adds a newline; it is not part of the bounded wire payload.
	raw := bytes.TrimSuffix(encoded.Bytes(), []byte{'\n'})
	// Match nativeprovider's canonical UTF-8 separator encoding. Skip escaped
	// backslashes so literal "\\u2028" and "\\u2029" text is not changed.
	var compact []byte
	for i := 0; i < len(raw); i++ {
		if raw[i] == '\\' && i+1 < len(raw) {
			if i+5 < len(raw) && (string(raw[i:i+6]) == `\u2028` || string(raw[i:i+6]) == `\u2029`) {
				if raw[i+5] == '8' {
					compact = append(compact, []byte("\u2028")...)
				} else {
					compact = append(compact, []byte("\u2029")...)
				}
				i += 5
				continue
			}
			compact = append(compact, raw[i], raw[i+1])
			i++
			continue
		}
		compact = append(compact, raw[i])
	}
	raw = compact
	if _, err := native.DecodeResponse(raw, request, source, original); err != nil {
		return nil, refused
	}
	return native.Frame(raw)
}

// Preserve the connection's original shared cutoff across request decoding and
// receipt-idle admission; exchange's own five-second budget cannot renew it.
func (s *scenario) connectionForward(cutoff int64, revalidate func() error, forward exchangeFunc) exchangeFunc {
	return func(ctx context.Context, request native.Request, original *native.Request) (native.Response, error) {
		if forward == nil || revalidate == nil || cutoff <= 0 || cutoff > s.sharedEnd || revalidate() != nil || s.fence(ctx) != nil || s.sharedLast >= cutoff {
			return native.Response{}, refused
		}
		return forward(ctx, request, original)
	}
}

func (s *scenario) exchange(ctx context.Context, body []byte, forward exchangeFunc, idle func(string) error) (frame []byte, done bool, err error) {
	defer func() {
		if err != nil {
			s.failed = true
		}
	}()
	if s.failed || s.recovered != nil || s.connections >= 16 || forward == nil {
		return nil, false, refused
	}
	if err = s.fence(ctx); err != nil {
		return nil, false, err
	}
	s.connections++
	r, e := native.DecodeRequest(body)
	if e != nil {
		return nil, false, refused
	}
	if r.Binding != s.ready.Binding || r.Incarnation != s.ready.Incarnation || r.Epoch != s.ready.Epoch {
		return nil, false, refused
	}
	var original *native.Request
	switch r.Operation {
	case "observe":
		if s.original != nil || s.counts.Observe >= 5 {
			return nil, false, refused
		}
		s.counts.Observe++
	case "answer":
		if s.original != nil || s.counts.Observe < 2 || s.prompt == nil || s.prompt.Source != s.ready.Source || s.counts.Answer != 0 || r.OptionOrdinal == nil || *r.OptionOrdinal != 2 || r.Expected == nil || r.Expected.NativeThreadID != s.ready.NativeThreadID || r.Expected.Generation != s.prompt.Generation || r.Expected.FullPromptSHA256 != s.prompt.FullPromptSHA256 || r.Authority == nil || !native.AuthorityCurrent(*r.Authority, s.now()) {
			return nil, false, refused
		}
		// isOther advertises a separate local-only path; it does not remove finite options.
		if len(s.prompt.Event.Questions) != 1 || s.prompt.Event.Questions[0].IsSecret || s.prompt.Event.Questions[0].Options == nil || len(*s.prompt.Event.Questions[0].Options) < 2 {
			return nil, false, refused
		}
		s.counts.Answer++
		s.original = &r
		s.commitment, e = native.ActionCommitment(r)
		if e != nil {
			return nil, false, refused
		}
	case "receipt":
		if !s.uncertain || s.original == nil || s.counts.Receipt != 0 || r.CommandID != s.original.CommandID || r.DeliveryID != s.original.DeliveryID || r.RequestKey != s.original.RequestKey || r.RequestSHA256 != s.commitment || idle == nil {
			return nil, false, refused
		}
		s.counts.Receipt++
		original = s.original
		if e = idle(s.commitment); e != nil {
			return nil, false, e
		}
	default:
		return nil, false, refused
	}
	deadline, activeSharedEnd, err := s.activeDeadline(ctx)
	if err != nil {
		return nil, false, err
	}
	active, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	response, e := forward(active, r, original)
	if err = s.fence(ctx); err != nil {
		return nil, false, err
	}
	if s.sharedLast >= activeSharedEnd {
		return nil, false, refused
	}
	if r.Operation == "answer" {
		if errors.Is(e, native.ErrUncertain) {
			s.uncertain = true
			return nil, false, nil
		}
		return nil, false, refused // Rust alone drops the applied Answer acknowledgement.
	}
	if e != nil {
		return nil, false, e
	}
	if response.Status == "refused" {
		return nil, false, refused
	}
	frame, e = encode(response, r, s.ready.Source, original)
	if e != nil {
		return nil, false, e
	}
	if r.Operation == "observe" {
		if response.Status != "observed" || response.Prompt == nil || response.Lifecycle == nil || response.Lifecycle.State != "busy" || response.Lifecycle.NativeThreadID != s.ready.NativeThreadID || response.Prompt.NativeThreadID != s.ready.NativeThreadID {
			return nil, false, refused
		}
		if s.prompt != nil && (s.prompt.Generation != response.Prompt.Generation || s.prompt.FullPromptSHA256 != response.Prompt.FullPromptSHA256) {
			return nil, false, refused
		}
		// Capture a private typed snapshot, not a caller-owned response pointer.
		raw, _ := json.Marshal(response.Prompt)
		var saved native.Observation
		if json.Unmarshal(raw, &saved) != nil {
			return nil, false, refused
		}
		s.prompt = &saved
		return frame, false, nil
	}
	if response.Status != "receipt" || response.Receipt == nil || response.Receipt.Operation != "answer" || response.Receipt.Outcome != "applied" || !response.Receipt.Entered || response.Receipt.Code != "accepted" {
		return nil, false, refused
	}
	s.recovered = response.Receipt
	if err = s.fence(ctx); err != nil {
		s.recovered = nil
		return nil, false, err
	}
	return frame, true, nil
}

func (s *scenario) idle(store *store, digest string) error {
	raw, err := store.read("app-native-idle.json")
	if err != nil {
		return err
	}
	var r idleRecord
	if decodeMetadata(raw, &r) != nil || r.Protocol != "ops-native-app-answer-idle-v1" || r.BindingSHA256 != s.ready.BindingSHA256 || r.Binding != s.ready.Binding || r.Source != s.ready.Source || r.Incarnation != s.ready.Incarnation || r.Epoch != s.ready.Epoch || r.NativeThreadID != s.ready.NativeThreadID || r.ActionCommitment != digest || r.Lifecycle != "safe_idle" || r.HandlerCompletions != 1 || r.AnswerAcksDropped != 1 || r.ScenarioEndMonotonicNS != s.ready.ScenarioEndMonotonicNS || r.TimeNamespace != s.ready.TimeNamespace {
		return refused
	}
	h := r.History
	if h.Bytes < 1 || h.Bytes > 262144 || !hash.MatchString(h.SHA256) || !h.Reopened || !h.WriterFlushed || !h.ExactCallAndTurn || !h.ExactFiniteAnswer || h.SavedVerifiedAnswers != 1 || !h.SentinelPreserved {
		return refused
	}
	return nil // Parent separately joins this source-owned observation to actual Rust proof.
}
func (s *scenario) component(protocol string) map[string]any {
	v := map[string]any{"protocol": protocol, "pid": os.Getpid(), "uid": os.Geteuid(), "nativePid": s.ready.PID, "bindingSha256": s.ready.BindingSHA256, "binding": s.ready.Binding, "source": s.ready.Source, "incarnation": s.ready.Incarnation, "epoch": s.ready.Epoch, "nativeThreadId": s.ready.NativeThreadID, "limits": fixedLimits, "scenarioEndMonotonicNs": s.ready.ScenarioEndMonotonicNS, "timeNamespace": s.ready.TimeNamespace}
	if protocol == "ops-native-app-answer-proxy-v1" {
		// This is a provisional component result, not terminal acceptance.
		// The parent must also verify successful process exit and settlement;
		// the unclaimed fields below deliberately remain false in this record.
		v["status"] = "passed"
		v["actionCommitment"] = s.commitment
		v["receipt"] = s.recovered
		v["requests"] = s.counts
		v["connections"] = s.connections
		v["uncertainAnswerExchanges"] = 1
		v["goInjectedLosses"] = 0
		v["forbiddenForwarded"] = 0
		v["unclaimed"] = map[string]bool{"appAuthorizationVerified": false, "hostJournalRecoveryVerified": false, "nativeReceiptPersisted": false, "catalogRecoveryVerified": false, "installedRecoveryVerified": false, "childProcessSettled": false, "parentCleanupVerified": false}
	}
	return v
}

func peer(conn *net.UnixConn, uid uint32) error {
	raw, err := conn.SyscallConn()
	if err != nil {
		return refused
	}
	valid := false
	if raw.Control(func(fd uintptr) {
		cred, e := unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
		valid = e == nil && cred.Uid == uid
	}) != nil || !valid {
		return refused
	}
	return nil
}

// The standalone qualifier binds once before serving any connections. Set the
// creation mask for this bind instead of chmod through a replaceable pathname.
// No caller runs this process-wide mask change concurrently with another bind.
func listenPrivateUnix(path string) (*net.UnixListener, error) {
	return listenPrivateUnixWith(path, net.ListenUnix)
}

// The controlled binder is private to tests, never selected by a CLI or record.
func listenPrivateUnixWith(path string, bind func(string, *net.UnixAddr) (*net.UnixListener, error)) (*net.UnixListener, error) {
	if bind == nil {
		return nil, refused
	}
	prior := unix.Umask(0177)
	defer unix.Umask(prior)
	listener, err := bind("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	if listener == nil {
		return nil, refused
	}
	listener.SetUnlinkOnClose(false)
	return listener, nil
}

func run() (err error) {
	if len(os.Args) != 1 {
		return refused
	}
	store, err := openStore(directory)
	if err != nil {
		return err
	}
	defer func() { err = store.close(err) }()
	b, err := store.read("app-binding.json")
	if err != nil {
		return err
	}
	a, err := store.read("app-native-admission.json")
	if err != nil {
		return err
	}
	r, err := store.read("app-native-ready.json")
	if err != nil {
		return err
	}
	namespace, err := openNamespace()
	if err != nil {
		return err
	}
	defer func() { err = namespace.close(err) }()
	localBefore := time.Now()
	sharedNow, err := sharedMonotonic()
	if err != nil {
		return err
	}
	ready, end, err := admit(b, a, r, uint32(os.Geteuid()), localBefore, sharedNow, namespace.identity)
	if err != nil {
		return err
	}
	socket, err := store.socket("app-native.sock")
	if err != nil {
		return err
	}
	proxy, err := native.New(native.Options{SocketPath: directory + "/app-native.sock", Directory: store.root, Socket: socket,
		PeerUID: ready.UID, PeerPID: ready.PID, Binding: ready.Binding, Incarnation: ready.Incarnation, Epoch: ready.Epoch, Source: ready.Source, Timeout: 5 * time.Second})
	if err != nil || store.revalidate() != nil || !store.absent("app-proxy.sock") {
		return refused
	}
	listener, err := listenPrivateUnix(directory + "/app-proxy.sock")
	if err != nil {
		return refused
	}
	listener.SetUnlinkOnClose(false)
	listenerClosed := false
	defer func() {
		if !listenerClosed {
			if listener.Close() != nil && err == nil {
				err = refused
			}
		}
	}()
	if listener.SetDeadline(end) != nil {
		return refused
	}
	// File returns an owned nonblocking duplicate. Never call its Fd method,
	// which would switch the shared socket description to blocking mode.
	acceptFile, err := listener.File()
	if err != nil {
		return refused
	}
	acceptFileClosed := false
	defer func() {
		if !acceptFileClosed {
			if closeErr := acceptFile.Close(); closeErr != nil {
				err = errors.Join(refused, err, closeErr)
			}
		}
	}()
	if acceptFile.SetReadDeadline(end) != nil {
		return refused
	}
	acceptRaw, err := acceptFile.SyscallConn()
	if err != nil {
		return refused
	}
	local, err := store.socket("app-proxy.sock")
	if err != nil {
		return err
	}
	sharedEnd, err := strconv.ParseInt(ready.ScenarioEndMonotonicNS, 10, 64)
	if err != nil {
		return refused
	}
	s := &scenario{ready: ready, end: end, now: time.Now, sharedEnd: sharedEnd, sharedLast: sharedNow, sharedClock: sharedMonotonic, namespaceCheck: namespace.check}
	if s.fence(context.Background()) != nil {
		return refused
	}
	if store.publish("app-proxy-ready.json", s.component("ops-native-app-answer-proxy-ready-v1"), end) != nil {
		return refused
	}
	ctx, cancel := context.WithDeadline(context.Background(), end)
	defer cancel()
	for s.connections < 16 {
		if s.fence(ctx) != nil || store.revalidate() != nil {
			return refused
		}
		conn, activeEnd, connectionSharedEnd, e := s.acceptConnection(ctx, acceptRaw.Read, acceptOps{accept: unix.Accept4, convert: net.FileConn, close: (*os.File).Close})
		if e != nil {
			return e
		}
		done, e := func() (done bool, err error) {
			defer func() {
				if conn.Close() != nil && err == nil {
					err = refused
				}
			}()
			if conn.SetDeadline(activeEnd) != nil || peer(conn, ready.UID) != nil {
				return false, refused
			}
			active, stop := context.WithDeadline(ctx, activeEnd)
			defer stop()
			current, e := store.socket("app-proxy.sock")
			if e != nil || current != local || store.revalidate() != nil {
				return false, refused
			}
			frame, e := io.ReadAll(io.LimitReader(conn, native.MaxPayload+5))
			if e != nil {
				return false, refused
			}
			body, e := native.Unframe(frame)
			if e != nil {
				return false, refused
			}
			out, done, e := s.exchange(active, body, s.connectionForward(connectionSharedEnd, store.revalidate, proxy.Exchange), func(digest string) error { return s.idle(store, digest) })
			if e != nil {
				return false, e
			}
			if store.revalidate() != nil || s.fence(active) != nil {
				return false, refused
			}
			if s.sharedLast >= connectionSharedEnd {
				return false, refused
			}
			current, e = store.socket("app-proxy.sock")
			if e != nil || current != local {
				return false, refused
			}
			if out != nil {
				n, e := io.Copy(conn, bytes.NewReader(out))
				if e != nil || n != int64(len(out)) || conn.CloseWrite() != nil {
					return false, refused
				}
			}
			if s.fence(active) != nil || s.sharedLast >= connectionSharedEnd {
				return false, refused
			}
			return done, nil
		}()
		if e != nil {
			return e
		}
		if done {
			if !s.uncertain || s.recovered == nil || s.counts.Answer != 1 || s.counts.Receipt != 1 || s.counts.Observe < 2 || s.counts.Observe > 5 || s.connections != s.counts.Observe+2 {
				return refused
			}
			acceptErr := acceptFile.Close()
			acceptFileClosed = true
			e = listener.Close()
			listenerClosed = true
			if acceptErr != nil || e != nil {
				return errors.Join(refused, acceptErr, e)
			}
			if store.revalidate() != nil || s.fence(ctx) != nil {
				return refused
			}
			// Both listener handles are closed. Publication, store and namespace
			// descriptors settle afterward; a close failure makes run fail and
			// prevents the parent from accepting this component record.
			if e = store.publish("app-proxy-answer.json", s.component("ops-native-app-answer-proxy-v1"), end); e != nil {
				return e
			}
			return s.fence(ctx)
		}
	}
	return refused
}

func main() {
	if run() != nil {
		_, _ = os.Stderr.WriteString("native_app_answer_proxy_refused\n")
		os.Exit(1)
	}
}
