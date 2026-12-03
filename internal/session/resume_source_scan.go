package session

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sync/atomic"
)

// Streaming primitives shared by the Claude and Codex resume-source guards
// (WO-DECK-RESUME-STALE-01). A session's conversation can have copies in
// several accounts; before a resume the guards pick the copy that contains
// every other copy, and refuse when none does. Everything here is read-only
// and bounded: transcripts reach hundreds of MB, so nothing reads a whole file
// into memory, and every read stops at the size the caller stat'ed, so a
// concurrent appender never makes a read run into a torn line.
//
// Line convention, shared by every function below: a "line" is the exact
// bytes between two '\n' (or between the start of the file and the first
// '\n'), WITHOUT the terminating '\n'. A final segment with no '\n' counts as
// a line only when it is valid JSON (a write that is still in progress never
// does). Offsets are the offset of a line's first byte.

// resumeSourceVerdict is what selection concluded about the copies of one
// conversation. The Claude and Codex plans share it.
type resumeSourceVerdict int

const (
	resumeSourceNoCopies      resumeSourceVerdict = iota // no exact copy anywhere
	resumeSourceNoData                                   // copies exist, none carries conversation data (stubs only)
	resumeSourceUndecidable                              // data copies exist but cannot be compared: legacy behaviour, no write
	resumeSourceTargetCurrent                            // the copy the resume reads already contains every other copy: no-op
	resumeSourceInstall                                  // the superset lives elsewhere: install it into the target
	resumeSourceDivergent                                // no copy contains all the others: refuse
)

func (v resumeSourceVerdict) String() string {
	switch v {
	case resumeSourceNoCopies:
		return "no_copies"
	case resumeSourceNoData:
		return "no_data"
	case resumeSourceUndecidable:
		return "undecidable"
	case resumeSourceTargetCurrent:
		return "target_current"
	case resumeSourceInstall:
		return "install"
	case resumeSourceDivergent:
		return "divergent"
	}
	return fmt.Sprintf("verdict(%d)", int(v))
}

const (
	// resumeScanWindow is the first backward window lastJSONLLine reads.
	resumeScanWindow = 256 << 10
	// resumeScanBuffer is the forward read buffer of the full-file scans.
	resumeScanBuffer = 1 << 20
	// resumeScanMaxLine bounds one decoded line, and the backward read.
	resumeScanMaxLine = 64 << 20
)

// errResumeScanUndecidable marks a file whose relevant part cannot be judged:
// its last 64 MiB hold no accepted line, or a line too long to decode may hold
// what a scan looked for. Callers treat it as "undecidable", never as absence.
var errResumeScanUndecidable = errors.New("conversation copy cannot be judged")

// resumeScanCount counts full-file scans (scanTopLevelUUIDs, scanForLines).
// The aligned probe and the tail read are not scans. Tests read it to prove
// that the cheap paths avoided a scan.
var resumeScanCount atomic.Int64

// lastJSONLLine returns the last line of path, within its first size bytes,
// for which accept returns true, and that line's offset. The line excludes its
// '\n' (see the convention above); when nothing is accepted, off is -1 and
// line is nil. size bounds the read: callers pass the size they stat'ed.
//
// It reads backward in windows that start at 256 KiB and double up to 64 MiB,
// evaluating each line once. Memory is bounded by the window. When the last
// 64 MiB hold no accepted line (in practice: a final line over 64 MiB, which
// cannot be decoded), the tail cannot be judged and the error wraps
// errResumeScanUndecidable; the caller must not treat the copy as ending at an
// earlier line.
func lastJSONLLine(path string, size int64, accept func(line []byte) bool) (off int64, line []byte, err error) {
	if size <= 0 {
		return -1, nil, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return -1, nil, err
	}
	defer f.Close()

	evaluatedFrom := size + 1 // lines starting at or after this offset were already evaluated
	window := int64(resumeScanWindow)
	for {
		if window > size {
			window = size
		}
		start := size - window
		buf := make([]byte, window)
		if _, err := io.ReadFull(io.NewSectionReader(f, start, window), buf); err != nil {
			return -1, nil, fmt.Errorf("read %s: %w", path, err)
		}
		end := len(buf)
		terminated := false
		if buf[end-1] == '\n' {
			end--
			terminated = true
		}
		for {
			nl := bytes.LastIndexByte(buf[:end], '\n')
			if nl < 0 && start > 0 {
				break // this line begins before the window
			}
			lineStart := nl + 1
			lineOff := start + int64(lineStart)
			if lineOff < evaluatedFrom {
				candidate := buf[lineStart:end]
				if len(candidate) > 0 && (terminated || json.Valid(candidate)) && accept(candidate) {
					return lineOff, append([]byte(nil), candidate...), nil
				}
			}
			if nl < 0 {
				return -1, nil, nil // reached the start of the file: nothing accepted
			}
			end = nl
			terminated = true
		}
		evaluatedFrom = start + int64(end) + 1
		if window >= resumeScanMaxLine {
			return -1, nil, fmt.Errorf("%w: %s has no accepted line in its last %d bytes", errResumeScanUndecidable, path, window)
		}
		window *= 2
		if window > resumeScanMaxLine {
			window = resumeScanMaxLine
		}
	}
}

// scanTopLevelUUIDs streams the first size bytes of path once and reports
// which uuids in want occur as the TOP-LEVEL "uuid" of a record whose "type"
// is not in suppressedConversationRecordTypes.
//
// A line is decoded only when it contains a wanted value as a JSON string
// ("<uuid>", quotes included), and the hit counts only when the decoded
// top-level uuid equals it. A parentUuid, a leafUuid, or a whole record nested
// inside a tool result therefore never counts. Searching for the value rather
// than for `"uuid":"` keeps the scan independent of JSON spacing.
//
// sawAnyUUID reports whether any line has a "uuid" key at all; false on a data
// file means a format this parser does not know. The scan stops as soon as
// every wanted uuid is found. A line over 64 MiB cannot be decoded and is
// skipped; when such a line was skipped and a wanted uuid was not found, the
// error wraps errResumeScanUndecidable, since the skipped line may hold it.
func scanTopLevelUUIDs(path string, size int64, want map[string]bool) (found map[string]bool, sawAnyUUID bool, err error) {
	found = map[string]bool{}
	needles := make(map[string][]byte, len(want))
	for u, ok := range want {
		if ok && u != "" {
			needles[u] = []byte(`"` + u + `"`)
		}
	}
	if len(needles) == 0 || size <= 0 {
		return found, false, nil
	}
	resumeScanCount.Add(1)
	f, err := os.Open(path)
	if err != nil {
		return found, false, err
	}
	defer f.Close()

	uuidKey := []byte(`"uuid"`)
	skippedLong := false
	cr := &countingReader{r: io.NewSectionReader(f, 0, size)}
	err = forEachResumeLine(cr, resumeScanMaxLine, func(line []byte, terminated bool) bool {
		if line == nil {
			skippedLong = true
			return true
		}
		if !bytes.Contains(line, uuidKey) {
			return true
		}
		if !terminated && !json.Valid(line) {
			return true
		}
		sawAnyUUID = true
		hit := false
		for u, needle := range needles {
			if !found[u] && bytes.Contains(line, needle) {
				hit = true
				break
			}
		}
		if !hit {
			return true
		}
		var rec struct {
			Type string `json:"type"`
			UUID string `json:"uuid"`
		}
		if json.Unmarshal(line, &rec) != nil {
			return true
		}
		if _, wanted := needles[rec.UUID]; wanted && !isSuppressedResumeRecordType(rec.Type) {
			found[rec.UUID] = true
		}
		return len(found) < len(needles)
	})
	if err != nil {
		return found, sawAnyUUID, fmt.Errorf("scan %s: %w", path, err)
	}
	if len(found) < len(needles) {
		if cr.n < size {
			return found, sawAnyUUID, shortScanError(path, cr.n, size)
		}
		if skippedLong {
			return found, sawAnyUUID, fmt.Errorf("%w: %s has a line over %d bytes that may hold a wanted record", errResumeScanUndecidable, path, resumeScanMaxLine)
		}
	}
	return found, sawAnyUUID, nil
}

// scanForLines streams the first size bytes of path once and reports which
// wanted lines occur in it as lines (see the convention above). want maps the
// sha256 of a line's exact bytes, without its '\n', to that line's length; a
// line is hashed only when its length is a wanted length, so memory is bounded
// by the longest wanted line. The scan stops once every wanted line is found.
func scanForLines(path string, size int64, want map[[32]byte]int) (found map[[32]byte]bool, err error) {
	found = map[[32]byte]bool{}
	lengths := map[int]bool{}
	maxLen := 0
	for _, n := range want {
		if n > 0 && n <= resumeScanMaxLine {
			lengths[n] = true
			if n > maxLen {
				maxLen = n
			}
		}
	}
	if maxLen == 0 || size <= 0 {
		return found, nil
	}
	resumeScanCount.Add(1)
	f, err := os.Open(path)
	if err != nil {
		return found, err
	}
	defer f.Close()

	cr := &countingReader{r: io.NewSectionReader(f, 0, size)}
	err = forEachResumeLine(cr, maxLen, func(line []byte, terminated bool) bool {
		if line == nil || !lengths[len(line)] {
			return true
		}
		if !terminated && !json.Valid(line) {
			return true
		}
		sum := sha256.Sum256(line)
		if n, ok := want[sum]; ok && n == len(line) {
			found[sum] = true
		}
		return len(found) < len(want)
	})
	if err != nil {
		return found, fmt.Errorf("scan %s: %w", path, err)
	}
	if len(found) < len(want) && cr.n < size {
		return found, shortScanError(path, cr.n, size)
	}
	return found, nil
}

// countingReader counts the bytes read through it, so a scan can tell a file
// that ended before its captured size from one it read to the end.
type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// shortScanError reports a file that ended before the size captured for it,
// which means it shrank after the capture. Its content can no longer be judged.
func shortScanError(path string, got, size int64) error {
	return fmt.Errorf("%w: %s ended at %d bytes, before the %d captured", errResumeScanUndecidable, path, got, size)
}

// alignedLineProbe reports whether candidate holds exactly line (without its
// '\n') as a whole line at offset off, within its first candidateSize bytes:
// off is 0 or the byte before it is '\n', the bytes match, and the byte after
// them is '\n' or the end of candidateSize. It is the O(1) containment check
// for verbatim copies and append-only growth: such a copy holds every line of
// the copy it grew from at the same offset.
func alignedLineProbe(candidate string, candidateSize, off int64, line []byte) bool {
	return alignedLineProbeSum(candidate, candidateSize, off, sha256.Sum256(line), len(line))
}

// alignedLineProbeSum is alignedLineProbe for a line known only by its sha256
// and length, so a caller does not have to keep large lines in memory.
func alignedLineProbeSum(candidate string, candidateSize, off int64, sum [32]byte, n int) bool {
	if off < 0 || n <= 0 || n > resumeScanMaxLine || off+int64(n) > candidateSize {
		return false
	}
	f, err := os.Open(candidate)
	if err != nil {
		return false
	}
	defer f.Close()
	var b [1]byte
	if off > 0 {
		if _, err := f.ReadAt(b[:], off-1); err != nil || b[0] != '\n' {
			return false
		}
	}
	end := off + int64(n)
	if end < candidateSize {
		if _, err := f.ReadAt(b[:], end); err != nil || b[0] != '\n' {
			return false
		}
	}
	h := sha256.New()
	copied, err := io.Copy(h, io.NewSectionReader(f, off, int64(n)))
	if err != nil || copied != int64(n) {
		return false
	}
	var got [32]byte
	copy(got[:], h.Sum(nil))
	return got == sum
}

// resumeScanFileContains reports whether the first size bytes of path contain
// needle, reading in 1 MiB chunks with an overlap so a needle split across two
// reads is still seen. It has no line limit: a long line never makes it fail.
func resumeScanFileContains(path string, size int64, needle []byte) (bool, error) {
	if size <= 0 || len(needle) == 0 {
		return false, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	r := io.NewSectionReader(f, 0, size)
	buf := make([]byte, resumeScanBuffer+len(needle))
	carry := 0
	var total int64
	for {
		n, rerr := r.Read(buf[carry:])
		total += int64(n)
		if n > 0 {
			window := buf[:carry+n]
			if bytes.Contains(window, needle) {
				return true, nil
			}
			keep := len(needle) - 1
			if keep > len(window) {
				keep = len(window)
			}
			copy(buf, window[len(window)-keep:])
			carry = keep
		}
		if rerr == io.EOF {
			if total < size {
				return false, shortScanError(path, total, size)
			}
			return false, nil
		}
		if rerr != nil {
			return false, rerr
		}
	}
}

// forEachResumeLine calls fn for every line read from r (see the convention
// above). terminated is false only for a final segment without '\n'. A line
// longer than maxLine is reported once as a nil line, without its bytes. fn
// returns false to stop early.
func forEachResumeLine(r io.Reader, maxLine int, fn func(line []byte, terminated bool) bool) error {
	br := bufio.NewReaderSize(r, resumeScanBuffer)
	var acc []byte
	tooLong := false
	for {
		frag, err := br.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			if !tooLong {
				if len(acc)+len(frag) > maxLine {
					tooLong = true
					acc = acc[:0]
				} else {
					acc = append(acc, frag...)
				}
			}
			continue
		}
		terminated := err == nil
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if terminated {
			frag = frag[:len(frag)-1]
		}
		switch {
		case tooLong || len(acc)+len(frag) > maxLine:
			if !fn(nil, terminated) {
				return nil
			}
		case len(acc) > 0:
			acc = append(acc, frag...)
			if !fn(acc, terminated) {
				return nil
			}
		case len(frag) > 0:
			if !fn(frag, terminated) {
				return nil
			}
		}
		acc = acc[:0]
		tooLong = false
		if !terminated {
			return nil
		}
	}
}

// isSuppressedResumeRecordType reports whether a record type is one that a
// cross-account copy drops (suppressedConversationRecordTypes): such a record
// is never a conversation's "last record".
func isSuppressedResumeRecordType(t string) bool {
	for _, s := range suppressedConversationRecordTypes {
		if t == s {
			return true
		}
	}
	return false
}
