//go:build linux && amd64

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"unsafe"

	native "github.com/asheshgoplani/agent-deck/internal/nativeprovider"
	unix "syscall"
)

const machine = "22222222-2222-4222-8222-222222222222"
const instance = "33333333-3333-4333-8333-333333333333"
const epoch = "44444444-4444-4444-8444-444444444444"
const thread = "55555555-5555-4555-8555-555555555555"
const generation = "66666666-6666-4666-8666-666666666666"
const requestID = "77777777-7777-4777-8777-777777777777"
const commandID = "88888888-8888-4888-8888-888888888888"
const deliveryID = "99999999-9999-4999-8999-999999999999"

// Store custody rejects symlinked ancestors. Use the same short, explicit
// Linux base as the socket fixture rather than inheriting a runner's TMPDIR.
func privateStoreRoot(t *testing.T) string {
	t.Helper()
	root, err := os.MkdirTemp("/tmp", "nap-")
	if err != nil {
		t.Fatal("short private fixture directory")
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(root); err != nil {
			t.Error("synthetic fixture directory cleanup")
		}
	})
	if os.Chmod(root, 0700) != nil {
		t.Fatal("root")
	}
	return root
}

func fixture(t *testing.T) (*scenario, native.Request, native.Response) {
	t.Helper()
	now := time.Now().UTC()
	binding := native.Binding{PersonID: owner, MachineID: machine, DeckSessionID: session}
	source := native.Source{NativeRevision: revision, NativePatchSHA256: strings.Repeat("a", 64)}
	options := []native.QuestionOption{{Label: "First", Description: "One"}, {Label: "Second", Description: "Two"}}
	event := native.QuestionEvent{CallID: "fixed-call", TurnID: "fixed-turn", IsBlocking: true,
		Questions: []native.Question{{ID: "fixed-question", Header: "Choice", Question: "Select", Options: &options}}}
	digest, err := native.PromptCommitment(instance, generation, thread, event)
	if err != nil {
		t.Fatal("prompt fixture")
	}
	prompt := native.Observation{Origin: "ordinary_question", Incarnation: instance, Generation: generation,
		NativeThreadID: thread, FullPromptSHA256: digest, Source: source, Event: event}
	ready := readiness{Protocol: readyProtocol, Status: "ready", PID: 42, UID: uint32(os.Geteuid()),
		BindingSHA256: strings.Repeat("b", 64), Binding: binding, Source: source,
		Incarnation: instance, Epoch: epoch, NativeThreadID: thread, Limits: fixedLimits}
	s := &scenario{ready: ready, end: now.Add(120 * time.Second), now: func() time.Time { return now }, sharedEnd: 220_000_000_000, sharedLast: 100_000_000_000,
		sharedClock: func() (int64, error) { return 100_000_000_000, nil }, namespaceCheck: func() error { return nil }}
	request := native.Request{Protocol: native.Protocol, Operation: "observe", RequestKey: requestID,
		Binding: binding, Incarnation: instance, Epoch: epoch}
	response := native.Response{Protocol: native.Protocol, Operation: "observe", RequestKey: requestID,
		Binding: binding, Incarnation: instance, Epoch: epoch, Status: "observed", Source: source,
		Prompt: &prompt, Lifecycle: &native.Lifecycle{NativeThreadID: thread, Generation: generation, State: "busy"}}
	return s, request, response
}

func requestBytes(t *testing.T, r native.Request) []byte {
	t.Helper()
	raw, err := native.EncodeRequest(r)
	if err != nil {
		t.Fatal("request fixture")
	}
	return raw
}

func answerFor(s *scenario, observe native.Request) native.Request {
	r := observe
	r.Operation = "answer"
	r.CommandID = commandID
	r.DeliveryID = deliveryID
	now := s.now().UTC()
	format := "2006-01-02T15:04:05.000Z"
	r.Authority = &native.Authority{Epoch: epoch, VerifiedAt: now.Add(-time.Second).Format(format),
		ExpiresAt: now.Add(time.Second).Format(format), CommandCreatedAt: now.Format(format), CommandExpiresAt: now.Add(time.Minute).Format(format)}
	r.Expected = &native.Expected{Generation: generation, NativeThreadID: thread, FullPromptSHA256: s.prompt.FullPromptSHA256}
	ordinal := 2
	r.OptionOrdinal = &ordinal
	return r
}

func TestAnswerAuthorityUsesUTCForNonUTCFrozenClock(t *testing.T) {
	for _, offset := range []int{-7 * 60 * 60, 5*60*60 + 30*60} {
		t.Run(strconv.Itoa(offset), func(t *testing.T) {
			s, observe, response := fixture(t)
			s.prompt = response.Prompt
			now := time.Date(2026, 12, 1, 12, 0, 0, 123000000, time.FixedZone("synthetic-local", offset))
			s.now = func() time.Time { return now }
			a := answerFor(s, observe)
			for _, stamp := range []struct {
				got  string
				want time.Time
			}{
				{a.Authority.VerifiedAt, now.Add(-time.Second)},
				{a.Authority.ExpiresAt, now.Add(time.Second)},
				{a.Authority.CommandCreatedAt, now},
				{a.Authority.CommandExpiresAt, now.Add(time.Minute)},
			} {
				parsed, err := time.Parse("2006-01-02T15:04:05.000Z", stamp.got)
				if err != nil || !parsed.Equal(stamp.want) {
					t.Fatal("authority timestamp changed instant")
				}
			}
			if !native.AuthorityCurrent(*a.Authority, now) || native.AuthorityCurrent(*a.Authority, now.Add(2*time.Second)) {
				t.Fatal("authority interval")
			}
			requestBytes(t, a)
		})
	}
}

func prepared(t *testing.T) (*scenario, native.Request, native.Request, native.Response) {
	t.Helper()
	s, observe, response := fixture(t)
	for i := 0; i < 2; i++ {
		frame, done, err := s.exchange(context.Background(), requestBytes(t, observe), func(context.Context, native.Request, *native.Request) (native.Response, error) { return response, nil }, nil)
		if err != nil || done || len(frame) == 0 {
			t.Fatal("observation setup")
		}
	}
	a := answerFor(s, observe)
	frame, done, err := s.exchange(context.Background(), requestBytes(t, a), func(context.Context, native.Request, *native.Request) (native.Response, error) {
		return native.Response{}, native.ErrUncertain
	}, nil)
	if err != nil || done || frame != nil {
		t.Fatal("uncertain setup")
	}
	digest, err := native.ActionCommitment(a)
	if err != nil {
		t.Fatal("commitment fixture")
	}
	r := observe
	r.Operation = "receipt"
	r.CommandID = a.CommandID
	r.DeliveryID = a.DeliveryID
	r.RequestSHA256 = digest
	proof := native.Receipt{RequestSHA256: digest, CommandID: a.CommandID, DeliveryID: a.DeliveryID, RequestKey: a.RequestKey,
		Binding: a.Binding, Incarnation: a.Incarnation, Epoch: a.Epoch, Operation: "answer", NativeThreadID: thread,
		Generation: generation, FullPromptSHA256: a.Expected.FullPromptSHA256, OptionOrdinal: a.OptionOrdinal, Outcome: "applied", Entered: true, Code: "accepted"}
	response = native.Response{Protocol: native.Protocol, Operation: "receipt", RequestKey: a.RequestKey,
		Binding: a.Binding, Incarnation: a.Incarnation, Epoch: a.Epoch, Status: "receipt", Receipt: &proof}
	return s, a, r, response
}

func TestOriginalReceiptRecoversAfterAuthorityExpiryWithoutAnotherAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, a, request, response := prepared(t)
		original, _ := native.EncodeRequest(a)
		later := s.now().Add(2 * time.Second)
		s.now = func() time.Time { return later }
		if native.AuthorityCurrent(*a.Authority, later) {
			t.Fatal("expiry setup")
		}
		called := 0
		idle := 0
		frame, done, err := s.exchange(context.Background(), requestBytes(t, request), func(ctx context.Context, actual native.Request, prior *native.Request) (native.Response, error) {
			called++
			raw, _ := native.EncodeRequest(*prior)
			if !bytes.Equal(raw, original) || actual != request {
				t.Fatal("original request changed")
			}
			deadline, ok := ctx.Deadline()
			if !ok || deadline.After(s.end) {
				t.Fatal("deadline widened")
			}
			if ctx.Err() != nil {
				t.Fatal("forwarded recovery context expired")
			}
			return response, nil
		}, func(digest string) error {
			idle++
			if digest != request.RequestSHA256 {
				t.Fatal("idle commitment")
			}
			return nil
		})
		if err != nil || !done || len(frame) == 0 || called != 1 || idle != 1 || s.counts != (counts{Observe: 2, Answer: 1, Receipt: 1}) {
			t.Fatal("recovery contract")
		}
		body, err := native.Unframe(frame)
		if err != nil {
			t.Fatal("frame")
		}
		decoded, err := native.DecodeResponse(body, request, s.ready.Source, &a)
		if err != nil || decoded.Receipt == nil || decoded.Receipt.RequestSHA256 != request.RequestSHA256 {
			t.Fatal("actual codec recovery")
		}
	})
}

func TestForbiddenOrRepeatedActionsNeverReachNative(t *testing.T) {
	for _, operation := range []string{"observe", "answer", "stop", "revoke", "resume"} {
		t.Run(operation, func(t *testing.T) {
			s, a, r, _ := prepared(t)
			raw := requestBytes(t, a)
			if operation == "stop" {
				r = a
				r.Operation = "stop"
				r.OptionOrdinal = nil
				r.Expected = &native.Expected{NativeThreadID: thread, LifecycleGeneration: generation}
				confirmed := true
				r.Confirmed = &confirmed
				raw = requestBytes(t, r)
				decoded, err := native.DecodeRequest(raw)
				if err != nil || decoded.Operation != "stop" || decoded.Confirmed == nil || !*decoded.Confirmed || decoded.Expected == nil || *decoded.Expected != *r.Expected || decoded.Authority == nil || !native.AuthorityCurrent(*decoded.Authority, s.now()) {
					t.Fatal("valid stop fixture")
				}
				if decoded.Binding != s.ready.Binding || decoded.Incarnation != s.ready.Incarnation || decoded.Epoch != s.ready.Epoch || s.fence(context.Background()) != nil {
					t.Fatal("stop fixture parent join")
				}
			} else if operation != "answer" {
				r.Operation = operation
				r.CommandID = ""
				r.DeliveryID = ""
				r.RequestSHA256 = ""
				raw, _ = json.Marshal(r)
			}
			beforeCounts, beforeConnections := s.counts, s.connections
			called := false
			_, _, err := s.exchange(context.Background(), raw, func(context.Context, native.Request, *native.Request) (native.Response, error) {
				called = true
				return native.Response{}, nil
			}, nil)
			if err == nil || called {
				t.Fatal("forbidden dispatch")
			}
			if operation == "stop" && (!errors.Is(err, refused) || !s.failed || s.counts != beforeCounts || s.connections != beforeConnections+1) {
				t.Fatal("valid stop did not reach scenario refusal")
			}
		})
	}
}

func TestReceiptSubstitutionAndMissingIdleStayUncertain(t *testing.T) {
	for _, field := range []string{"command", "delivery", "key", "digest", "incarnation"} {
		t.Run(field, func(t *testing.T) {
			s, _, r, response := prepared(t)
			switch field {
			case "command":
				r.CommandID = machine
			case "delivery":
				r.DeliveryID = machine
			case "key":
				r.RequestKey = machine
			case "digest":
				r.RequestSHA256 = strings.Repeat("f", 64)
			case "incarnation":
				r.Incarnation = machine
			}
			called, idleCalls := 0, 0
			_, done, err := s.exchange(context.Background(), requestBytes(t, r), func(context.Context, native.Request, *native.Request) (native.Response, error) {
				called++
				return response, nil
			}, func(string) error { idleCalls++; return nil })
			if err == nil || done || called != 0 || idleCalls != 0 || s.recovered != nil {
				t.Fatal("substitution admitted or wrong boundary")
			}
		})
	}
	t.Run("refusing-idle", func(t *testing.T) {
		s, _, r, response := prepared(t)
		called, idleCalls := 0, 0
		_, done, err := s.exchange(context.Background(), requestBytes(t, r), func(context.Context, native.Request, *native.Request) (native.Response, error) {
			called++
			return response, nil
		}, func(digest string) error {
			idleCalls++
			if digest != s.commitment {
				t.Fatal("idle commitment")
			}
			return refused
		})
		if err == nil || done || called != 0 || idleCalls != 1 || s.recovered != nil {
			t.Fatal("idle refusal not reached")
		}
	})
	t.Run("missing-idle", func(t *testing.T) {
		s, _, r, response := prepared(t)
		called := 0
		_, done, err := s.exchange(context.Background(), requestBytes(t, r), func(context.Context, native.Request, *native.Request) (native.Response, error) {
			called++
			return response, nil
		}, nil)
		if err == nil || done || called != 0 || s.recovered != nil {
			t.Fatal("missing idle admitted")
		}
	})
}

func TestLostReceiptNeverPermitsReplay(t *testing.T) {
	s, _, r, _ := prepared(t)
	calls := 0
	f := func(context.Context, native.Request, *native.Request) (native.Response, error) {
		calls++
		return native.Response{}, native.ErrClosed
	}
	for i := 0; i < 2; i++ {
		_, done, err := s.exchange(context.Background(), requestBytes(t, r), f, func(string) error { return nil })
		if err == nil || done {
			t.Fatal("lost receipt passed")
		}
		if calls != 1 {
			t.Fatalf("receipt attempt %d forwarded %d times", i+1, calls)
		}
	}
	if calls != 1 || s.recovered != nil {
		t.Fatal("receipt retried")
	}
}

func TestFinitePromptAndIdentityAreJoinedBeforeAnswer(t *testing.T) {
	for _, field := range []string{"pairing", "source", "thread", "ordinal", "prompt", "free-text"} {
		t.Run(field, func(t *testing.T) {
			s, o, response := fixture(t)
			for i := 0; i < 2; i++ {
				_, _, err := s.exchange(context.Background(), requestBytes(t, o), func(context.Context, native.Request, *native.Request) (native.Response, error) { return response, nil }, nil)
				if err != nil {
					t.Fatal("setup")
				}
			}
			a := answerFor(s, o)
			switch field {
			case "pairing":
				a.Binding.MachineID = instance
			case "source":
				s.ready.Source.NativePatchSHA256 = strings.Repeat("d", 64)
			case "thread":
				a.Expected.NativeThreadID = machine
			case "ordinal":
				v := 1
				a.OptionOrdinal = &v
			case "prompt":
				a.Expected.FullPromptSHA256 = strings.Repeat("d", 64)
			}
			raw := requestBytes(t, a)
			if field == "free-text" {
				raw = append(raw[:len(raw)-1], []byte(",\"text\":\"private-canary\"}")...)
			}
			called := false
			_, _, err := s.exchange(context.Background(), raw, func(context.Context, native.Request, *native.Request) (native.Response, error) {
				called = true
				return native.Response{}, native.ErrUncertain
			}, nil)
			if err == nil || called {
				t.Fatal("changed finite request forwarded")
			}
		})
	}
}

func TestObserveAndConnectionBoundsRemainFinite(t *testing.T) {
	s, r, response := fixture(t)
	calls := 0
	f := func(context.Context, native.Request, *native.Request) (native.Response, error) {
		calls++
		return response, nil
	}
	for i := 0; i < 5; i++ {
		if _, _, err := s.exchange(context.Background(), requestBytes(t, r), f, nil); err != nil {
			t.Fatal("within bound")
		}
	}
	if _, _, err := s.exchange(context.Background(), requestBytes(t, r), f, nil); err == nil || calls != 5 {
		t.Fatal("sixth observation")
	}
	s, r, response = fixture(t)
	s.connections = 16
	if _, _, err := s.exchange(context.Background(), requestBytes(t, r), f, nil); err == nil || calls != 5 {
		t.Fatal("connection bound")
	}
}

func TestAbsoluteEndAndCancellationCannotPublishRecovery(t *testing.T) {
	for _, kind := range []string{"expired", "cancelled", "during-idle"} {
		t.Run(kind, func(t *testing.T) {
			s, _, r, response := prepared(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			calls, idleCalls := 0, 0
			if kind == "expired" {
				s.end = s.now()
			}
			if kind == "cancelled" {
				cancel()
			}
			_, done, err := s.exchange(ctx, requestBytes(t, r), func(context.Context, native.Request, *native.Request) (native.Response, error) {
				calls++
				return response, nil
			}, func(string) error { idleCalls++; s.end = s.now(); return nil })
			wantIdleCalls := 0
			if kind == "during-idle" {
				wantIdleCalls = 1
			}
			if idleCalls != wantIdleCalls {
				t.Fatal("deadline/cancellation did not reach the intended idle boundary")
			}
			if err == nil || done || calls != 0 || s.recovered != nil {
				t.Fatal("deadline/cancellation bypass")
			}
			if kind == "cancelled" && !errors.Is(err, context.Canceled) {
				t.Fatal("primary cancellation replaced")
			}
		})
	}
}

func TestMetadataRejectsDuplicateUnknownMissingAndInvalidUnicode(t *testing.T) {
	valid := []byte(`{"totalSeconds":120,"maxConnections":16,"ioSeconds":5,"payloadBytes":65536}`)
	var got limits
	if decodeMetadata(valid, &got) != nil || got != fixedLimits {
		t.Fatal("valid metadata")
	}
	for _, raw := range [][]byte{[]byte(`{"totalSeconds":120,"maxConnections":16,"ioSeconds":5,"payloadBytes":65536,"payloadBytes":65536}`), []byte(`{"totalSeconds":120,"maxConnections":16,"ioSeconds":5}`), []byte(`{"totalSeconds":120,"maxConnections":16,"ioSeconds":5,"payloadBytes":65536,"extra":0}`), []byte(`{"totalSeconds":120,"maxConnections":16,"ioSeconds":5,"payloadBytes":"\ud800"}`)} {
		if decodeMetadata(raw, &got) == nil {
			t.Fatal("malformed metadata accepted")
		}
	}
	var namespace namespaceIdentity
	if decodeMetadata([]byte(`{"device":"4","inode":"4026531834"}`), &namespace) != nil || namespace != (namespaceIdentity{"4", "4026531834"}) {
		t.Fatal("valid string metadata")
	}
	for _, raw := range [][]byte{[]byte(`{"device":"\ud800","inode":"4026531834"}`), []byte(`{"device":"\udc00","inode":"4026531834"}`)} {
		var typed namespaceIdentity
		if json.Unmarshal(raw, &typed) != nil || typed.Device != "\ufffd" {
			t.Fatal("invalid unicode must reach a typed string")
		}
		if _, err := native.Frame(raw); err == nil {
			t.Fatal("invalid unicode framing accepted")
		}
		if decodeMetadata(raw, &namespace) == nil {
			t.Fatal("invalid unicode string metadata accepted")
		}
	}
}

func TestPrivateRecordReadbackDetectsReplacementAndPending(t *testing.T) {
	for _, kind := range []string{"replace", "pending", "link", "mode"} {
		t.Run(kind, func(t *testing.T) {
			root := privateStoreRoot(t)
			if os.Chmod(root, 0700) != nil {
				t.Fatal("root")
			}
			name := "app-binding.json"
			raw := []byte(`{"fixed":1}`)
			if os.WriteFile(filepath.Join(root, name), raw, 0600) != nil {
				t.Fatal("write")
			}
			store, err := openStore(root)
			if err != nil {
				t.Fatal("open")
			}
			defer store.close(nil)
			first, err := store.read(name)
			if err != nil || !bytes.Equal(first, raw) {
				t.Fatal("read")
			}
			switch kind {
			case "replace":
				if os.Rename(filepath.Join(root, name), filepath.Join(root, "old")) != nil {
					t.Fatal("rename")
				}
				if os.WriteFile(filepath.Join(root, name), raw, 0600) != nil {
					t.Fatal("replace")
				}
			case "pending":
				if os.WriteFile(filepath.Join(root, "."+name+".pending"), nil, 0600) != nil {
					t.Fatal("pending")
				}
			case "link":
				if os.Link(filepath.Join(root, name), filepath.Join(root, "alias")) != nil {
					t.Fatal("link")
				}
			case "mode":
				if os.Chmod(filepath.Join(root, name), 0640) != nil {
					t.Fatal("chmod")
				}
			}
			if store.revalidate() == nil {
				t.Fatal("changed custody accepted")
			}
		})
	}
}

func TestSharedDeadlineCannotResetOrUseFloatParsing(t *testing.T) {
	now := time.Unix(1796126400, 123456789)
	end, err := scenarioEnd("161123456790", now, 100123456789)
	if err != nil || end.Sub(now) != 61*time.Second+time.Nanosecond {
		t.Fatal("lossless end")
	}
	for _, v := range []string{"100123456789", "220123456790", "1.61123456790e11", "0161123456790", "-1", "9223372036854775808"} {
		if _, err := scenarioEnd(v, now, 100123456789); err == nil {
			t.Fatal("deadline accepted")
		}
	}
	for _, wall := range []time.Time{now.Add(-24 * time.Hour), now.Add(24 * time.Hour)} {
		shifted, e := scenarioEnd("161123456790", wall, 100123456789)
		if e != nil || shifted.Sub(wall) != end.Sub(now) {
			t.Fatal("wall time changed shared remaining budget")
		}
	}
	late, e := scenarioEnd("161123456790", now, 101123456789)
	if e != nil || late.Sub(now) != 60*time.Second+time.Nanosecond {
		t.Fatal("setup did not consume shared budget")
	}
}

func TestActualNativeProxyUsesUnchangedFramesAndOriginalReceipt(t *testing.T) {
	// This is a local synthetic native peer, not a Rust handler witness. The
	// fixture nevertheless calls the real New/Exchange/socket/codec paths.
	root := privateStoreRoot(t)
	socketPath := filepath.Join(root, "app-native.sock")
	if len(socketPath) > 107 {
		t.Fatal("socket path bound")
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socketPath, Net: "unix"})
	if err != nil {
		t.Fatal("listener")
	}
	defer listener.Close()
	if os.Chmod(socketPath, 0600) != nil {
		t.Fatal("socket mode")
	}
	store, err := openStore(root)
	if err != nil {
		t.Fatal("store")
	}
	defer store.close(nil)
	s, o, observed := fixture(t)
	zone := time.FixedZone("synthetic-local", 5*60*60+30*60)
	s.now = func() time.Time { return time.Now().In(zone) }
	// Four bounded exchanges share a scenario budget that also includes setup
	// and scheduling gaps. Each exchange still has its own five-second I/O cap.
	const exchangeTimeout = 5 * time.Second
	s.end = time.Now().Add(30 * time.Second)
	s.ready.PID = int32(os.Getpid())
	identity, err := store.socket("app-native.sock")
	if err != nil {
		t.Fatal("socket identity")
	}
	proxy, err := native.New(native.Options{SocketPath: socketPath, Directory: store.root, Socket: identity,
		PeerPID: int32(os.Getpid()), PeerUID: uint32(os.Geteuid()), Binding: s.ready.Binding, Incarnation: instance, Epoch: epoch, Source: s.ready.Source, Timeout: exchangeTimeout})
	if err != nil {
		t.Fatal("actual New")
	}
	expectedFrames := make(chan []byte, 4)
	queueRequest := func(request native.Request) []byte {
		raw := requestBytes(t, request)
		frame, e := native.Frame(raw)
		if e != nil {
			t.Fatal("expected request frame")
		}
		expectedFrames <- frame
		return raw
	}
	settled := make(chan error, 1)
	go func() {
		var original *native.Request
		for i := 0; i < 4; i++ {
			if listener.SetDeadline(s.end) != nil {
				settled <- refused
				return
			}
			conn, e := listener.AcceptUnix()
			if e != nil {
				settled <- refused
				return
			}
			e = func() error {
				defer conn.Close()
				ioEnd := time.Now().Add(exchangeTimeout)
				if s.end.Before(ioEnd) {
					ioEnd = s.end
				}
				if conn.SetDeadline(ioEnd) != nil {
					return refused
				}
				frame, e := io.ReadAll(io.LimitReader(conn, native.MaxPayload+5))
				if e != nil {
					return refused
				}
				select {
				case expected := <-expectedFrames:
					if !bytes.Equal(frame, expected) {
						return refused
					}
				default:
					return refused
				}
				body, e := native.Unframe(frame)
				if e != nil {
					return refused
				}
				r, e := native.DecodeRequest(body)
				if e != nil {
					return refused
				}
				if i == 2 {
					if r.Operation != "answer" {
						return refused
					}
					saved := r
					original = &saved
					return nil
				}
				response := observed
				if i == 3 {
					if original == nil || r.Operation != "receipt" {
						return refused
					}
					digest, e := native.ActionCommitment(*original)
					if e != nil {
						return refused
					}
					response = native.Response{Protocol: native.Protocol, Operation: "receipt", RequestKey: r.RequestKey, Binding: r.Binding, Incarnation: r.Incarnation, Epoch: r.Epoch, Status: "receipt",
						Receipt: &native.Receipt{RequestSHA256: digest, CommandID: original.CommandID, DeliveryID: original.DeliveryID, RequestKey: original.RequestKey, Binding: original.Binding, Incarnation: original.Incarnation, Epoch: original.Epoch, Operation: "answer", NativeThreadID: thread, Generation: generation, FullPromptSHA256: original.Expected.FullPromptSHA256, OptionOrdinal: original.OptionOrdinal, Outcome: "applied", Entered: true, Code: "accepted"}}
				} else if r.Operation != "observe" {
					return refused
				}
				out, e := encode(response, r, s.ready.Source, original)
				if e != nil {
					return e
				}
				n, e := conn.Write(out)
				if e != nil || n != len(out) {
					return refused
				}
				return conn.CloseWrite()
			}()
			if e != nil {
				settled <- e
				return
			}
		}
		settled <- nil
	}()
	defer func() {
		listener.Close()
		select {
		case err := <-settled:
			if err != nil {
				t.Error("synthetic peer completed with an error")
			}
		case <-time.After(exchangeTimeout + time.Second):
			t.Error("synthetic peer not settled")
		}
	}()
	ctx, cancel := context.WithDeadline(context.Background(), s.end)
	defer cancel()
	for i := 0; i < 2; i++ {
		if _, done, e := s.exchange(ctx, queueRequest(o), proxy.Exchange, nil); e != nil || done {
			t.Fatal("actual observation")
		}
	}
	a := answerFor(s, o)
	a.Authority.ExpiresAt = s.now().Add(30 * time.Second).UTC().Format("2006-01-02T15:04:05.000Z")
	frame, done, err := s.exchange(ctx, queueRequest(a), proxy.Exchange, nil)
	if err != nil || done || frame != nil || !s.uncertain {
		t.Fatal("actual lost acknowledgement")
	}
	r := o
	r.Operation = "receipt"
	r.CommandID = a.CommandID
	r.DeliveryID = a.DeliveryID
	r.RequestSHA256 = s.commitment
	frame, done, err = s.exchange(ctx, queueRequest(r), proxy.Exchange, func(digest string) error {
		if digest != s.commitment {
			return refused
		}
		return nil
	})
	if err != nil || !done || len(frame) == 0 || s.recovered == nil {
		t.Fatal("actual receipt recovery")
	}
}

func TestMetadataAdmissionJoinsParentBindingReadyAndSharedEnd(t *testing.T) {
	s, _, _ := fixture(t)
	now := s.now()
	shared := int64(100_000_000_000)
	end := strconv.FormatInt(shared+int64(120*time.Second), 10)
	namespace := namespaceIdentity{"4", "4026531834"}
	b := bindingRecord{Protocol: "ops-native-app-answer-binding-v2", ScenarioStartMonotonicNS: strconv.FormatInt(shared, 10), ScenarioEndMonotonicNS: end, TimeNamespace: namespace, UID: uint32(os.Geteuid()), Binding: s.ready.Binding, Source: s.ready.Source, SourceEpoch: strings.Repeat("c", 64)}
	b.Qualification.BridgeRevision = strings.Repeat("d", 40)
	b.Qualification.EvidenceSHA256 = strings.Repeat("e", 64)
	braw, _ := json.Marshal(b)
	a := admission{Protocol: "ops-native-app-answer-admission-v1", NativePID: s.ready.PID, UID: s.ready.UID, BindingSHA256: digest(braw), Binding: b.Binding, Source: b.Source, ScenarioEndMonotonicNS: end, TimeNamespace: namespace}
	r := s.ready
	r.BindingSHA256 = a.BindingSHA256
	r.ScenarioEndMonotonicNS = end
	r.TimeNamespace = namespace
	araw, _ := json.Marshal(a)
	rraw, _ := json.Marshal(r)
	if _, got, e := admit(braw, araw, rraw, uint32(os.Geteuid()), now, shared, namespace); e != nil || !got.Equal(now.Add(120*time.Second)) {
		t.Fatal("valid admission")
	}
	for _, field := range []string{"pid", "pairing", "source", "hash", "end", "limits", "namespace", "namespace-format"} {
		t.Run(field, func(t *testing.T) {
			changed := r
			bindingRaw, admissionRaw := braw, araw
			ownNamespace := namespace
			switch field {
			case "pid":
				changed.PID++
			case "pairing":
				changed.Binding.MachineID = instance
			case "source":
				changed.Source.NativePatchSHA256 = strings.Repeat("f", 64)
			case "hash":
				changed.BindingSHA256 = strings.Repeat("f", 64)
			case "end":
				changed.ScenarioEndMonotonicNS = strconv.FormatInt(shared+int64(119*time.Second), 10)
			case "limits":
				changed.Limits.MaxConnections = 17
			case "namespace":
				changed.TimeNamespace.Inode = "4026531835"
			case "namespace-format":
				ownNamespace.Device = "04"
				changedBinding, changedAdmission := b, a
				changedBinding.TimeNamespace = ownNamespace
				changedAdmission.TimeNamespace = ownNamespace
				changed.TimeNamespace = ownNamespace
				var err error
				bindingRaw, err = json.Marshal(changedBinding)
				if err != nil {
					t.Fatal("namespace binding fixture")
				}
				changedAdmission.BindingSHA256 = digest(bindingRaw)
				changed.BindingSHA256 = changedAdmission.BindingSHA256
				admissionRaw, err = json.Marshal(changedAdmission)
				if err != nil {
					t.Fatal("namespace admission fixture")
				}
				if ownNamespace.valid() || changedBinding.TimeNamespace != ownNamespace || changedAdmission.TimeNamespace != ownNamespace || changed.TimeNamespace != ownNamespace || changedAdmission.BindingSHA256 != digest(bindingRaw) || changed.BindingSHA256 != digest(bindingRaw) {
					t.Fatal("namespace format fixture must retain parent joins")
				}
			}
			raw, _ := json.Marshal(changed)
			if field == "namespace-format" {
				var typedBinding bindingRecord
				var typedAdmission admission
				var typedReady readiness
				if decodeMetadata(bindingRaw, &typedBinding) != nil || decodeMetadata(admissionRaw, &typedAdmission) != nil || decodeMetadata(raw, &typedReady) != nil {
					t.Fatal("namespace format fixture must reach admission")
				}
			}
			if _, _, e := admit(bindingRaw, admissionRaw, raw, uint32(os.Geteuid()), now, shared, ownNamespace); e == nil {
				t.Fatal("changed parent join admitted")
			}
		})
	}
	if _, _, e := admit(braw, araw, rraw, uint32(os.Geteuid()), now, shared, namespaceIdentity{"4", "4026531835"}); e == nil {
		t.Fatal("own namespace mismatch")
	}
}

func TestPublishedRecordsAreExclusiveAndSettled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		root := privateStoreRoot(t)
		store, err := openStore(root)
		if err != nil {
			t.Fatal("mode failure store fixture")
		}
		defer store.close(nil)
		chmods, closes := 0, 0
		var held *os.File
		ops := publicationOps{link: linkAt, unlink: unlinkAt, sync: unix.Fsync,
			chmod: func(file *os.File, mode os.FileMode) error {
				chmods++
				held = file
				if mode != 0600 {
					t.Fatal("publisher requested a non-private mode")
				}
				return unix.EIO
			},
			close: func(file *os.File) error { closes++; return file.Close() },
		}
		if store.publishWith("app-proxy-ready.json", map[string]any{"accepted": false}, time.Now().Add(time.Second), ops) == nil || chmods != 1 || closes != 1 || held == nil {
			t.Fatal("mode failure did not refuse and close the owned descriptor")
		}
		if _, err := held.Stat(); !errors.Is(err, os.ErrClosed) {
			t.Fatal("mode failure retained the created descriptor")
		}
		if _, err := os.Lstat(filepath.Join(root, "app-proxy-ready.json")); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("mode failure published readiness")
		}
		pending, err := os.ReadFile(filepath.Join(root, ".app-proxy-ready.json.pending"))
		if err != nil || len(pending) != 0 {
			t.Fatal("mode failure wrote a provisional record")
		}
	})
	// The publisher owns the newly created descriptor, so a restrictive umask
	// must not prevent it from establishing the exact private record mode.
	// No test in this package runs in parallel; restore the process mask before
	// checking outcomes or reopening the committed record.
	synctest.Test(t, func(t *testing.T) {
		for _, mask := range []int{0077, 0200, 0400, 0600} {
			root := privateStoreRoot(t)
			store, err := openStore(root)
			if err != nil {
				t.Fatal("umask store fixture")
			}
			value := map[string]any{"protocol": "umask-control", "accepted": false}
			err = func() error {
				previous := unix.Umask(mask)
				defer unix.Umask(previous)
				return store.publish("app-proxy-ready.json", value, time.Now().Add(time.Second))
			}()
			store.close(nil)
			if err != nil {
				t.Fatalf("private publication refused under umask %04o", mask)
			}
			reopened, err := openStore(root)
			if err != nil {
				t.Fatal("reopen umask publication")
			}
			raw, readErr := reopened.read("app-proxy-ready.json")
			var actual unix.Stat_t
			statErr := statAt(reopened.fd, "app-proxy-ready.json", &actual, atSymlinkNoFollow)
			reopened.close(nil)
			want, _ := json.Marshal(value)
			if readErr != nil || statErr != nil || !bytes.Equal(raw, want) || actual.Mode&07777 != 0600 || actual.Nlink != 1 {
				t.Fatal("private publication did not survive reopen with exact bytes and mode")
			}
			if _, err := os.Lstat(filepath.Join(root, ".app-proxy-ready.json.pending")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("successful umask publication retained its pending marker")
			}
		}
	})
	synctest.Test(t, func(t *testing.T) {
		root := privateStoreRoot(t)
		if os.Chmod(root, 0700) != nil {
			t.Fatal("root")
		}
		store, err := openStore(root)
		if err != nil {
			t.Fatal("store")
		}
		defer store.close(nil)
		value := map[string]any{"protocol": "fixed-control", "accepted": false}
		end := time.Now().Add(time.Second)
		if store.publish("app-proxy-ready.json", value, end) != nil {
			t.Fatal("publication")
		}
		original, err := store.read("app-proxy-ready.json")
		var originalStat unix.Stat_t
		if err != nil || statAt(store.fd, "app-proxy-ready.json", &originalStat, atSymlinkNoFollow) != nil {
			t.Fatal("original publication")
		}
		if store.publish("app-proxy-ready.json", map[string]any{"protocol": "different-control", "accepted": true}, end) == nil {
			t.Fatal("overwrite")
		}
		after, err := store.read("app-proxy-ready.json")
		var afterStat unix.Stat_t
		if err != nil || statAt(store.fd, "app-proxy-ready.json", &afterStat, atSymlinkNoFollow) != nil ||
			!bytes.Equal(after, original) || afterStat.Dev != originalStat.Dev || afterStat.Ino != originalStat.Ino {
			t.Fatal("refused duplicate changed original publication")
		}
		if _, err := os.Lstat(filepath.Join(root, ".app-proxy-ready.json.pending")); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("pending retained on success")
		}
		if store.publish("app-proxy-answer.json", value, time.Now()) == nil {
			t.Fatal("late publication")
		}
		if _, err := os.Lstat(filepath.Join(root, "app-proxy-answer.json")); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("late result exists")
		}
	})
}

func TestSharedClockRollbackExpiryAndNamespaceFailureStopBeforeForward(t *testing.T) {
	for _, kind := range []string{"rollback", "expired", "clock-failure", "namespace"} {
		t.Run(kind, func(t *testing.T) {
			s, r, response := fixture(t)
			called := false
			switch kind {
			case "rollback":
				s.sharedClock = func() (int64, error) { return s.sharedLast - 1, nil }
			case "expired":
				s.sharedClock = func() (int64, error) { return s.sharedEnd, nil }
			case "clock-failure":
				s.sharedClock = func() (int64, error) { return s.sharedLast, errors.New("private-clock-canary") }
			case "namespace":
				s.namespaceCheck = func() error { return refused }
			}
			_, done, err := s.exchange(context.Background(), requestBytes(t, r), func(context.Context, native.Request, *native.Request) (native.Response, error) {
				called = true
				return response, nil
			}, nil)
			if err == nil || done || called || !errors.Is(err, refused) {
				t.Fatal("clock or namespace bypass")
			}
		})
	}
}

func TestActiveSharedFiveSecondsCannotExtendUnderControlledLocalClock(t *testing.T) {
	s, r, response := fixture(t)
	counter := s.sharedLast
	s.sharedClock = func() (int64, error) { return counter, nil }
	calls := 0
	frame, done, err := s.exchange(context.Background(), requestBytes(t, r), func(context.Context, native.Request, *native.Request) (native.Response, error) {
		calls++
		counter += int64(5 * time.Second)
		return response, nil
	}, nil)
	if err == nil || done || frame != nil || s.prompt != nil || calls != 1 {
		t.Fatal("shared active deadline bypass")
	}
}

func TestCapturedAdmissionIsRecheckedBeforeAnswerForward(t *testing.T) {
	for _, kind := range []string{"unchanged", "equal-replacement", "changed", "pending", "clock-at-cutoff"} {
		t.Run(kind, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				root := privateStoreRoot(t)
				store, err := openStore(root)
				if err != nil {
					t.Fatal("store")
				}
				defer store.close(nil)
				name := "app-native-admission.json"
				raw := []byte(`{"synthetic":true}`)
				if os.WriteFile(filepath.Join(root, name), raw, 0600) != nil {
					t.Fatal("admission fixture")
				}
				if _, err := store.read(name); err != nil {
					t.Fatal("initial admission capture")
				}
				s, observe, response := fixture(t)
				for i := 0; i < 2; i++ {
					frame, done, err := s.exchange(context.Background(), requestBytes(t, observe), func(context.Context, native.Request, *native.Request) (native.Response, error) { return response, nil }, nil)
					if err != nil || done || len(frame) == 0 {
						t.Fatal("observation setup")
					}
				}
				request := answerFor(s, observe)
				body := requestBytes(t, request)
				cutoff, clock := s.activeSharedEnd(), s.sharedLast
				s.sharedClock = func() (int64, error) { return clock, nil }
				// The body and original admission have already been read. Replacement
				// preserves the old inode under a second name, so inode reuse cannot
				// accidentally make the negative fixture indistinguishable.
				switch kind {
				case "equal-replacement":
					if os.Rename(filepath.Join(root, name), filepath.Join(root, "retained-admission")) != nil || os.WriteFile(filepath.Join(root, name), raw, 0600) != nil {
						t.Fatal("replace admission")
					}
				case "changed":
					if os.WriteFile(filepath.Join(root, name), []byte(`{"synthetic":false}`), 0600) != nil {
						t.Fatal("change admission")
					}
				case "pending":
					if os.WriteFile(filepath.Join(root, "."+name+".pending"), nil, 0600) != nil {
						t.Fatal("pending admission")
					}
				}
				checks, forwards := 0, 0
				forward := s.connectionForward(cutoff, func() error {
					checks++
					err := store.revalidate()
					if kind == "clock-at-cutoff" {
						clock = cutoff
					}
					return err
				}, func(_ context.Context, actual native.Request, prior *native.Request) (native.Response, error) {
					forwards++
					if prior != nil || !bytes.Equal(requestBytes(t, actual), body) {
						t.Fatal("forwarded Answer changed")
					}
					return native.Response{}, native.ErrUncertain
				})
				frame, done, err := s.exchange(context.Background(), body, forward, nil)
				if checks != 1 || done || frame != nil || s.recovered != nil {
					t.Fatal("forwarding boundary not exercised")
				}
				if kind == "unchanged" {
					if err != nil || forwards != 1 || !s.uncertain || s.failed {
						t.Fatal("unchanged admission blocked Answer")
					}
				} else if !errors.Is(err, refused) || forwards != 0 || s.uncertain || !s.failed {
					t.Fatal("changed admission or elapsed cutoff reached native")
				}
			})
		})
	}
}

func TestPrivateSocketModeIsSetAtCreationWithoutPathChmod(t *testing.T) {
	// A permissive incoming mask makes the binder's stricter creation mask
	// observable. This test stays serial because umask is process-wide.
	priorMask := unix.Umask(0077)
	t.Cleanup(func() { unix.Umask(priorMask) })
	for _, kind := range []string{"unchanged", "replaced-during-bind"} {
		t.Run(kind, func(t *testing.T) {
			root := privateStoreRoot(t)
			path := filepath.Join(root, "app-proxy.sock")
			store, err := openStore(root)
			if err != nil {
				t.Fatal("store")
			}
			defer store.close(nil)
			var before, after unix.Stat_t
			binds := 0
			listener, err := listenPrivateUnixWith(path, func(network string, address *net.UnixAddr) (*net.UnixListener, error) {
				binds++
				listener, err := net.ListenUnix(network, address)
				if err != nil {
					return nil, err
				}
				// Register ownership before any assertion can abort this callback.
				t.Cleanup(func() { listener.Close() })
				if _, err := store.socket("app-proxy.sock"); err != nil {
					t.Fatal("socket not private at creation")
				}
				if kind == "replaced-during-bind" {
					if os.Rename(path, filepath.Join(root, "retained-socket")) != nil || os.WriteFile(path, []byte("foreign"), 0600) != nil || os.Chmod(path, 0640) != nil || statAt(store.fd, "app-proxy.sock", &before, atSymlinkNoFollow) != nil {
						t.Fatal("socket replacement fixture")
					}
				}
				return listener, nil
			})
			if mask := unix.Umask(0077); mask != 0077 {
				t.Fatalf("binder left umask %#o, want incoming 0077", mask)
			}
			if err != nil || binds != 1 {
				t.Fatal("private bind not reached")
			}
			_, err = store.socket("app-proxy.sock")
			if kind == "unchanged" {
				if err != nil || listener.Close() != nil {
					t.Fatal("private socket refused")
				}
			} else {
				if err == nil || listener.Close() != nil || statAt(store.fd, "app-proxy.sock", &after, atSymlinkNoFollow) != nil || stamp(before) != stamp(after) || after.Mode&07777 != 0640 {
					t.Fatal("replacement admitted, changed or unlinked")
				}
				got, err := os.ReadFile(path)
				if err != nil || string(got) != "foreign" {
					t.Fatal("replacement contents changed")
				}
			}
		})
	}
}

func TestIdleRequiresExactOriginalCommitmentAndSharedNamespace(t *testing.T) {
	for _, kind := range []string{"valid", "commitment", "namespace", "end", "history"} {
		t.Run(kind, func(t *testing.T) {
			s, _, _, _ := prepared(t)
			s.ready.ScenarioEndMonotonicNS = "220000000000"
			s.ready.TimeNamespace = namespaceIdentity{"4", "4026531834"}
			idle := idleRecord{Protocol: "ops-native-app-answer-idle-v1", BindingSHA256: s.ready.BindingSHA256, Binding: s.ready.Binding, Source: s.ready.Source, Incarnation: instance, Epoch: epoch, NativeThreadID: thread, ActionCommitment: s.commitment, Lifecycle: "safe_idle", HandlerCompletions: 1, AnswerAcksDropped: 1,
				History: history{Bytes: 1, SHA256: strings.Repeat("a", 64), Reopened: true, WriterFlushed: true, ExactCallAndTurn: true, ExactFiniteAnswer: true, SavedVerifiedAnswers: 1, SentinelPreserved: true}, ScenarioEndMonotonicNS: s.ready.ScenarioEndMonotonicNS, TimeNamespace: s.ready.TimeNamespace}
			switch kind {
			case "commitment":
				idle.ActionCommitment = strings.Repeat("f", 64)
			case "namespace":
				idle.TimeNamespace.Inode = "4026531835"
			case "end":
				idle.ScenarioEndMonotonicNS = "220000000001"
			case "history":
				idle.History.SavedVerifiedAnswers = 2
			}
			root := privateStoreRoot(t)
			if os.Chmod(root, 0700) != nil {
				t.Fatal("root")
			}
			raw, _ := json.Marshal(idle)
			if os.WriteFile(filepath.Join(root, "app-native-idle.json"), raw, 0600) != nil {
				t.Fatal("write")
			}
			store, err := openStore(root)
			if err != nil {
				t.Fatal("store")
			}
			defer store.close(nil)
			if got := s.idle(store, s.commitment); (got == nil) != (kind == "valid") {
				t.Fatal("idle join")
			}
		})
	}
}

func TestOwnedDescriptorClosePreservesPrimaryAndActuallyCloses(t *testing.T) {
	root := privateStoreRoot(t)
	if os.Chmod(root, 0700) != nil {
		t.Fatal("root")
	}
	store, err := openStore(root)
	if err != nil {
		t.Fatal("store")
	}
	fd := store.fd
	marker := errors.New("private-primary-canary")
	if store.close(marker) != marker {
		t.Fatal("primary replaced")
	}
	var st unix.Stat_t
	if !errors.Is(unix.Fstat(fd, &st), unix.EBADF) {
		t.Fatal("directory descriptor retained")
	}
	n := &namespaceHandle{fd: -1}
	if n.close(marker) != marker {
		t.Fatal("namespace primary replaced")
	}
	store, err = openStore(root)
	if err != nil {
		t.Fatal("second store")
	}
	if unix.Close(store.fd) != nil {
		t.Fatal("controlled close")
	}
	if store.close(marker) != marker {
		t.Fatal("secondary close replaced primary")
	}
}

func TestFiniteOptionRemainsAvailableWhenOtherIsLocalOnly(t *testing.T) {
	for _, kind := range []string{"finite", "other-ordinal", "free-text", "other-key", "secret", "no-second-finite"} {
		t.Run(kind, func(t *testing.T) {
			s, o, response := fixture(t)
			question := &response.Prompt.Event.Questions[0]
			question.IsOther = true
			if kind == "secret" {
				question.IsSecret = true
			}
			if kind == "no-second-finite" {
				options := (*question.Options)[:1]
				question.Options = &options
			}
			digest, e := native.PromptCommitment(instance, generation, thread, response.Prompt.Event)
			if e != nil {
				t.Fatal("other prompt setup")
			}
			response.Prompt.FullPromptSHA256 = digest
			observed := 0
			for i := 0; i < 2; i++ {
				frame, done, err := s.exchange(context.Background(), requestBytes(t, o), func(context.Context, native.Request, *native.Request) (native.Response, error) {
					observed++
					return response, nil
				}, nil)
				if err != nil || done || len(frame) == 0 {
					t.Fatal("actual Other-present observation rejected")
				}
			}
			if observed != 2 || !s.prompt.Event.Questions[0].IsOther {
				t.Fatal("Other-present prompt not reached")
			}
			a := answerFor(s, o)
			if kind == "other-ordinal" {
				v := 3
				a.OptionOrdinal = &v
			}
			raw := requestBytes(t, a)
			if kind == "free-text" {
				raw = append(raw[:len(raw)-1], []byte(",\"text\":\"private-canary\"}")...)
			}
			if kind == "other-key" {
				raw = append(raw[:len(raw)-1], []byte(",\"other\":true}")...)
			}
			calls := 0
			frame, done, err := s.exchange(context.Background(), raw, func(_ context.Context, actual native.Request, prior *native.Request) (native.Response, error) {
				calls++
				if actual.OptionOrdinal == nil || *actual.OptionOrdinal != 2 || prior != nil || actual.Expected.FullPromptSHA256 != digest {
					t.Fatal("finite request changed")
				}
				return native.Response{}, native.ErrUncertain
			}, nil)
			if kind == "finite" {
				if err != nil || done || frame != nil || calls != 1 || !s.uncertain || s.original == nil {
					t.Fatal("finite Other-present option blocked")
				}
			} else {
				if err == nil || done || calls != 0 || s.original != nil {
					t.Fatal("local-only Other path forwarded")
				}
			}
		})
	}
}

func TestPublicationAnchorsCreatedInodeAcrossLinkTransitions(t *testing.T) {
	for _, kind := range []string{"unchanged", "pending-before-link", "pending-after-link", "final-after-link", "content-after-link", "extra-link"} {
		t.Run(kind, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				root := privateStoreRoot(t)
				if os.Chmod(root, 0700) != nil {
					t.Fatal("root")
				}
				store, err := openStore(root)
				if err != nil {
					t.Fatal("store")
				}
				defer store.close(nil)
				name := "app-proxy-ready.json"
				pending := "." + name + ".pending"
				value := map[string]any{"accepted": false}
				raw, _ := json.Marshal(value)
				links, unlinks, syncs, injected := 0, 0, 0, 0
				var original, replacement unix.Stat_t
				var replacementBytes []byte
				replace := func(target string) {
					if os.Rename(filepath.Join(root, target), filepath.Join(root, "retained-"+target)) != nil {
						t.Fatal("controlled rename")
					}
					if os.WriteFile(filepath.Join(root, target), raw, 0600) != nil {
						t.Fatal("equal-byte replacement")
					}
					if statAt(store.fd, target, &replacement, atSymlinkNoFollow) != nil || replacement.Dev == original.Dev && replacement.Ino == original.Ino {
						t.Fatal("replacement must have a distinct inode")
					}
					var err error
					replacementBytes, err = os.ReadFile(filepath.Join(root, target))
					if err != nil || !bytes.Equal(replacementBytes, raw) {
						t.Fatal("replacement body fixture")
					}
					injected++
				}
				ops := publicationOps{
					link: func(from int, old string, to int, next string, flags int) error {
						links++
						if from != store.fd || to != store.fd || old != pending || next != name || flags != 0 {
							t.Fatal("fixed link changed")
						}
						if statAt(from, old, &original, atSymlinkNoFollow) != nil || original.Nlink != 1 {
							t.Fatal("original pending inode")
						}
						if kind == "pending-before-link" {
							replace(pending)
						}
						return linkAt(from, old, to, next, flags)
					},
					unlink: func(fd int, target string, flags int) error {
						unlinks++
						var current unix.Stat_t
						if fd != store.fd || target != pending || flags != 0 || statAt(fd, target, &current, atSymlinkNoFollow) != nil || current.Dev != original.Dev || current.Ino != original.Ino || current.Nlink != 2 {
							t.Fatal("unowned pending removal")
						}
						return unlinkAt(fd, target, flags)
					},
					sync: func(fd int) error {
						syncs++
						if syncs == 1 {
							switch kind {
							case "pending-after-link":
								replace(pending)
							case "final-after-link":
								replace(name)
							case "content-after-link":
								changed := []byte(`{"accepted":true }`)
								path := filepath.Join(root, pending)
								before, err := os.Stat(path)
								if err != nil || len(changed) != len(raw) || bytes.Equal(changed, raw) {
									t.Fatal("same-size content fixture")
								}
								if os.WriteFile(path, changed, 0600) != nil || os.Chtimes(path, before.ModTime(), before.ModTime()) != nil {
									t.Fatal("content change")
								}
								var current unix.Stat_t
								if statAt(store.fd, pending, &current, atSymlinkNoFollow) != nil {
									t.Fatal("content fixture stat")
								}
								expected := stamp(original)
								expected.Links, expected.CTime = 2, current.Ctim
								if stamp(current) != expected {
									t.Fatal("content fixture changed a checked stamp field")
								}
								injected++
							case "extra-link":
								if os.Link(filepath.Join(root, pending), filepath.Join(root, "extra")) != nil {
									t.Fatal("extra link")
								}
								injected++
							}
						}
						return unix.Fsync(fd)
					},
				}
				err = store.publishWith(name, value, time.Now().Add(time.Second), ops)
				if links != 1 {
					t.Fatal("publication transition not reached")
				}
				if kind == "unchanged" {
					var final unix.Stat_t
					if err != nil || unlinks != 1 || syncs != 2 || injected != 0 || !store.absent(pending) || statAt(store.fd, name, &final, atSymlinkNoFollow) != nil || final.Ino != original.Ino || final.Dev != original.Dev || final.Nlink != 1 {
						t.Fatal("owned publication failed")
					}
					got, e := store.read(name)
					if e != nil || !bytes.Equal(got, raw) {
						t.Fatal("published body")
					}
				} else {
					if err == nil || unlinks != 0 || injected != 1 || store.absent(pending) {
						t.Fatal("substituted staging custody accepted or removed")
					}
					if kind == "pending-before-link" || kind == "pending-after-link" {
						var after unix.Stat_t
						got, e := os.ReadFile(filepath.Join(root, pending))
						if e != nil || !bytes.Equal(got, replacementBytes) || statAt(store.fd, pending, &after, atSymlinkNoFollow) != nil || after.Dev != replacement.Dev || after.Ino != replacement.Ino {
							t.Fatal("rollback changed the replacement pending record")
						}
					}
					if kind == "final-after-link" {
						var after unix.Stat_t
						got, e := os.ReadFile(filepath.Join(root, name))
						if e != nil || !bytes.Equal(got, replacementBytes) || statAt(store.fd, name, &after, atSymlinkNoFollow) != nil || after.Dev != replacement.Dev || after.Ino != replacement.Ino {
							t.Fatal("rollback changed the replacement final record")
						}
					}
				}
			})
		})
	}
}

func TestStandardClockAdapterUsesOneMonotonicClock(t *testing.T) {
	readMonotonic := func() unix.Timespec {
		var sample unix.Timespec
		// Linux CLOCK_MONOTONIC is 1; this independent read does not use
		// the adapter or its selector constant as the clock oracle.
		_, _, errno := unix.Syscall(unix.SYS_CLOCK_GETTIME, 1, uintptr(unsafe.Pointer(&sample)), 0)
		runtime.KeepAlive(&sample)
		if errno != 0 {
			t.Fatal("independent monotonic read")
		}
		return sample
	}
	before := readMonotonic()
	var first, second unix.Timespec
	if clockGettime(clockMonotonic, &first) != nil || clockGettime(clockMonotonic, &second) != nil {
		t.Fatal("monotonic call")
	}
	after := readMonotonic()
	if first.Sec < before.Sec || first.Sec == before.Sec && first.Nsec < before.Nsec ||
		second.Sec > after.Sec || second.Sec == after.Sec && second.Nsec > after.Nsec {
		t.Fatal("adapter did not sample CLOCK_MONOTONIC")
	}
	if first.Sec < 0 || first.Nsec < 0 || first.Nsec >= 1_000_000_000 || second.Sec < first.Sec || second.Sec == first.Sec && second.Nsec < first.Nsec {
		t.Fatal("monotonic values")
	}
	if clockGettime(0, &second) != unix.EINVAL || clockGettime(clockMonotonic, nil) != unix.EINVAL {
		t.Fatal("foreign clock admitted")
	}
}

func TestStandardStatAdapterStaysAnchoredAndDoesNotFollowLinks(t *testing.T) {
	root := t.TempDir()
	fd, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal("directory")
	}
	defer unix.Close(fd)
	if os.WriteFile(filepath.Join(root, "record"), []byte("synthetic"), 0600) != nil || os.Symlink("record", filepath.Join(root, "link")) != nil {
		t.Fatal("fixtures")
	}
	var a, b unix.Stat_t
	if statAt(fd, "record", &a, atSymlinkNoFollow) != nil || statAt(fd, "link", &b, atSymlinkNoFollow) != nil || a.Mode&unix.S_IFMT != unix.S_IFREG || b.Mode&unix.S_IFMT != unix.S_IFLNK || a.Ino == b.Ino {
		t.Fatal("no-follow")
	}
	if statAt(fd, "absent", &b, atSymlinkNoFollow) != unix.ENOENT {
		t.Fatal("errno")
	}
}

func TestStandardLinkAndUnlinkPreserveTheOwnedInode(t *testing.T) {
	root := t.TempDir()
	fd, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal("directory")
	}
	defer unix.Close(fd)
	if os.WriteFile(filepath.Join(root, "pending"), []byte("synthetic"), 0600) != nil {
		t.Fatal("fixture")
	}
	var original, current unix.Stat_t
	if statAt(fd, "pending", &original, atSymlinkNoFollow) != nil || linkAt(fd, "pending", fd, "final", 0) != nil || statAt(fd, "final", &current, atSymlinkNoFollow) != nil || original.Ino != current.Ino || current.Nlink != 2 {
		t.Fatal("link")
	}
	if linkAt(fd, "pending", fd, "final", 0) != unix.EEXIST {
		t.Fatal("exclusive link")
	}
	if unlinkAt(fd, "pending", 0) != nil || statAt(fd, "final", &current, atSymlinkNoFollow) != nil || original.Ino != current.Ino || current.Nlink != 1 {
		t.Fatal("unlink")
	}
}

func TestStandardAdaptersRejectPathsFlagsAndInvalidDescriptors(t *testing.T) {
	root := t.TempDir()
	fd, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal("directory")
	}
	defer unix.Close(fd)
	if os.WriteFile(filepath.Join(root, "retained"), []byte("synthetic"), 0600) != nil {
		t.Fatal("fixture")
	}
	var info unix.Stat_t
	for _, name := range []string{"", ".", "..", "../retained", "/retained", "child/retained", "bad\x00name", strings.Repeat("a", 256)} {
		if statAt(fd, name, &info, atSymlinkNoFollow) != unix.EINVAL || linkAt(fd, name, fd, "final", 0) != unix.EINVAL || linkAt(fd, "retained", fd, name, 0) != unix.EINVAL || unlinkAt(fd, name, 0) != unix.EINVAL {
			t.Fatal("path admitted")
		}
	}
	if statAt(fd, "retained", &info, 0) != unix.EINVAL || statAt(fd, "retained", nil, atSymlinkNoFollow) != unix.EINVAL || statAt(-1, "retained", &info, atSymlinkNoFollow) != unix.EINVAL || linkAt(fd, "retained", fd, "final", 1) != unix.EINVAL || unlinkAt(fd, "retained", 1) != unix.EINVAL {
		t.Fatal("flags or descriptor admitted")
	}
	if raw, e := os.ReadFile(filepath.Join(root, "retained")); e != nil || string(raw) != "synthetic" {
		t.Fatal("refusal changed file")
	}
	if _, e := os.Lstat(filepath.Join(root, "final")); !errors.Is(e, os.ErrNotExist) {
		t.Fatal("refusal linked file")
	}
}

// Controlled original-clock records. No socket, clock syscall or process is used.
func originalClockRecords(t *testing.T, start, end string) (bindingRecord, admission, readiness, namespaceIdentity) {
	t.Helper()
	s, _, _ := fixture(t)
	ns := namespaceIdentity{"4", "4026531834"}
	b := bindingRecord{Protocol: "ops-native-app-answer-binding-v2", UID: uint32(os.Geteuid()), Binding: s.ready.Binding, Source: s.ready.Source,
		SourceEpoch: strings.Repeat("c", 64), ScenarioStartMonotonicNS: start, ScenarioEndMonotonicNS: end, TimeNamespace: ns}
	b.Qualification.BridgeRevision = strings.Repeat("d", 40)
	b.Qualification.EvidenceSHA256 = strings.Repeat("e", 64)
	raw, e := json.Marshal(b)
	if e != nil {
		t.Fatal(e)
	}
	a := admission{Protocol: "ops-native-app-answer-admission-v1", NativePID: s.ready.PID, UID: b.UID, BindingSHA256: digest(raw), Binding: b.Binding, Source: b.Source, ScenarioEndMonotonicNS: end, TimeNamespace: ns}
	r := s.ready
	r.BindingSHA256 = a.BindingSHA256
	r.ScenarioEndMonotonicNS = end
	r.TimeNamespace = ns
	return b, a, r, ns
}
func admitClockRecords(t *testing.T, b bindingRecord, a admission, r readiness, local time.Time, shared int64, ns namespaceIdentity) (time.Time, error) {
	t.Helper()
	br, e := json.Marshal(b)
	if e != nil {
		t.Fatal(e)
	}
	ar, e := json.Marshal(a)
	if e != nil {
		t.Fatal(e)
	}
	rr, e := json.Marshal(r)
	if e != nil {
		t.Fatal(e)
	}
	_, end, e := admit(br, ar, rr, uint32(os.Geteuid()), local, shared, ns)
	return end, e
}
func TestOriginalClockConsumesSetupAndConvertsFromEarlierLocalSample(t *testing.T) {
	const start int64 = 9007199254740993
	const end int64 = start + int64(120*time.Second)
	b, a, r, ns := originalClockRecords(t, strconv.FormatInt(start, 10), strconv.FormatInt(end, 10))
	local := time.Unix(100, 0)
	got, e := admitClockRecords(t, b, a, r, local, start+int64(30*time.Second), ns)
	if e != nil || !got.Equal(local.Add(90*time.Second)) {
		t.Fatal("setup must consume original interval")
	}
	// A delayed shared-clock bracket uses the earlier local sample, never a new end.
	delayed, e := admitClockRecords(t, b, a, r, local, start+int64(31*time.Second), ns)
	if e != nil || !delayed.Equal(local.Add(89*time.Second)) || !delayed.Before(got) {
		t.Fatal("delayed conversion widened")
	}
	for _, now := range []int64{start - 1, end, end + 1} {
		if _, e := admitClockRecords(t, b, a, r, local, now, ns); e == nil {
			t.Fatal("future origin or expired original admitted")
		}
	}
}
func TestOriginalBindingClockSubstitutionCannotBeHiddenByResealedHashes(t *testing.T) {
	for _, kind := range []string{"end", "namespace", "span", "start-leading-zero", "start-overflow", "end-overflow"} {
		t.Run(kind, func(t *testing.T) {
			b, a, r, ns := originalClockRecords(t, "100000000000", "220000000000")
			local := time.Unix(100, 0)
			shared := int64(130000000000)
			if kind == "end-overflow" {
				const maxEnd int64 = 1<<63 - 1
				const start = maxEnd - int64(119*time.Second)
				b, a, r, ns = originalClockRecords(t, strconv.FormatInt(start, 10), strconv.FormatInt(maxEnd, 10))
				shared = start + int64(30*time.Second)
			}
			if _, e := admitClockRecords(t, b, a, r, local, shared, ns); e != nil {
				t.Fatal("positive admission did not reach boundary")
			}
			switch kind {
			case "end":
				b.ScenarioEndMonotonicNS = "219999999999"
			case "namespace":
				b.TimeNamespace.Inode = "4026531835"
			case "span":
				b.ScenarioStartMonotonicNS = "99999999999"
			case "start-leading-zero":
				b.ScenarioStartMonotonicNS = "0100000000000"
			case "start-overflow":
				b.ScenarioStartMonotonicNS = "9223372036854775808"
			case "end-overflow":
				b.ScenarioEndMonotonicNS = "9223372036854775808"
				a.ScenarioEndMonotonicNS = b.ScenarioEndMonotonicNS
				r.ScenarioEndMonotonicNS = b.ScenarioEndMonotonicNS
			}
			// Reseal every binding hash so the new clock join, not an old hash, rejects.
			br, _ := json.Marshal(b)
			a.BindingSHA256 = digest(br)
			r.BindingSHA256 = a.BindingSHA256
			if _, e := admitClockRecords(t, b, a, r, local, shared, ns); e == nil {
				t.Fatal("substituted clock admitted")
			}
		})
	}
}
func TestOriginalBindingRejectsNumericMissingDuplicateAndLegacyClockShape(t *testing.T) {
	b, a, r, ns := originalClockRecords(t, "9007199254740993", "9007319254740993")
	local := time.Unix(100, 0)
	br, _ := json.Marshal(b)
	ar, _ := json.Marshal(a)
	rr, _ := json.Marshal(r)
	if _, _, e := admit(br, ar, rr, uint32(os.Geteuid()), local, 9007199254740993, ns); e != nil {
		t.Fatal("lossless positive")
	}
	for _, mutate := range []func([]byte) []byte{
		func(v []byte) []byte {
			return bytes.Replace(v, []byte(`"scenarioStartMonotonicNs":"9007199254740993"`), []byte(`"scenarioStartMonotonicNs":9007199254740993`), 1)
		},
		func(v []byte) []byte {
			return bytes.Replace(v, []byte(`"scenarioStartMonotonicNs":"9007199254740993",`), nil, 1)
		},
		func(v []byte) []byte {
			return append(append([]byte{}, v[:len(v)-1]...), []byte(`,"scenarioStartMonotonicNs":"9007199254740993"}`)...)
		},
		func(v []byte) []byte { return bytes.Replace(v, []byte("binding-v2"), []byte("binding-v1"), 1) },
	} {
		changed := mutate(br)
		if bytes.Equal(changed, br) {
			t.Fatal("mutation not reached")
		}
		a.BindingSHA256 = digest(changed)
		r.BindingSHA256 = a.BindingSHA256
		ar, _ = json.Marshal(a)
		rr, _ = json.Marshal(r)
		if _, _, e := admit(changed, ar, rr, uint32(os.Geteuid()), local, 9007199254740993, ns); e == nil {
			t.Fatal("invalid original clock shape")
		}
	}
}

func TestPrivateStoreRootDoesNotInheritSymlinkedTempBase(t *testing.T) {
	// Do not initialize testing's temporary parent before setting either base.
	base, err := os.MkdirTemp("/tmp", "nap-base-")
	if err != nil {
		t.Fatal("controlled temporary base")
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(base); err != nil {
			t.Error("controlled temporary base cleanup")
		}
	})
	link := filepath.Join(base, "temp-link")
	if os.Symlink("/tmp", link) != nil {
		t.Fatal("controlled temp symlink")
	}
	t.Setenv("TMPDIR", link)
	t.Setenv("GOTMPDIR", link)
	root := privateStoreRoot(t)
	store, err := openStore(root)
	if err != nil {
		t.Fatal("explicit private base rejected")
	}
	defer store.close(nil)
	alias := filepath.Join(link, filepath.Base(root))
	actual, err := os.Stat(root)
	if err != nil {
		t.Fatal("private root fixture")
	}
	aliased, err := os.Stat(alias)
	if err != nil || !os.SameFile(actual, aliased) {
		t.Fatal("negative alias must resolve to the same private root")
	}
	if other, err := openStore(alias); err == nil {
		other.close(nil)
		t.Fatal("symlinked ancestor accepted")
	}
}

func TestFailedPublicationRevokesOnlyItsCreatedRecord(t *testing.T) {
	for _, kind := range []string{"second-sync", "foreign-final"} {
		t.Run(kind, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				root := privateStoreRoot(t)
				store, err := openStore(root)
				if err != nil {
					t.Fatal("store")
				}
				defer store.close(nil)
				name := "app-proxy-answer.json"
				foreign := []byte(`{"foreign":true}`)
				var replacement unix.Stat_t
				syncs := 0
				ops := publicationOps{link: linkAt, unlink: unlinkAt, sync: func(fd int) error {
					syncs++
					if syncs == 2 {
						if _, err := os.Lstat(filepath.Join(root, "."+name+".pending")); !errors.Is(err, os.ErrNotExist) {
							t.Fatal("second sync must follow removal of the pending name")
						}
						created, err := os.ReadFile(filepath.Join(root, name))
						if err != nil || !bytes.Equal(created, []byte(`{"status":"passed"}`)) {
							t.Fatal("second sync must follow creation of the final record")
						}
						if kind == "foreign-final" {
							if os.Rename(filepath.Join(root, name), filepath.Join(root, "retained-created")) != nil || os.WriteFile(filepath.Join(root, name), foreign, 0600) != nil || statAt(fd, name, &replacement, atSymlinkNoFollow) != nil {
								t.Fatal("controlled foreign replacement")
							}
						}
						return unix.EIO
					}
					return unix.Fsync(fd)
				}}
				if store.publishWith(name, map[string]any{"status": "passed"}, time.Now().Add(time.Second), ops) == nil || syncs != 2 || store.absent("."+name+".pending") {
					t.Fatal("second sync refusal not reached")
				}
				// Reopen through the real admission path, independently of the failed
				// publisher's cached files. Its success record must not be readable.
				reopened, err := openStore(root)
				if err != nil {
					t.Fatal("reopen store")
				}
				defer reopened.close(nil)
				if got, err := reopened.read(name); err == nil || got != nil {
					t.Fatal("failed publication retained an admitted record")
				}
				got, err := os.ReadFile(filepath.Join(root, name))
				if kind == "second-sync" {
					if err != nil || len(got) != 0 {
						t.Fatal("created success contents were not revoked")
					}
				} else {
					var after unix.Stat_t
					if err != nil || !bytes.Equal(got, foreign) || statAt(reopened.fd, name, &after, atSymlinkNoFollow) != nil || stamp(after) != stamp(replacement) {
						t.Fatal("foreign replacement was invalidated")
					}
					retained, err := os.ReadFile(filepath.Join(root, "retained-created"))
					if err != nil || len(retained) != 0 {
						t.Fatal("retained created inode was not revoked")
					}
				}
			})
		})
	}
}

func TestResponseEncodingPreservesBoundedHTMLPayload(t *testing.T) {
	for _, kind := range []string{"html", "line-separator", "paragraph-separator", "literal-backslashes", "mixed-separators", "exact-limit", "over-limit"} {
		t.Run(kind, func(t *testing.T) {
			s, request, response := fixture(t)
			question := &response.Prompt.Event.Questions[0]
			question.Question = strings.Repeat("<>&", 4000)
			renderedQuestion := ""
			switch kind {
			case "line-separator":
				question.Question = strings.Repeat("\u2028", 12000)
				renderedQuestion = question.Question
			case "paragraph-separator":
				question.Question = strings.Repeat("\u2029", 12000)
				renderedQuestion = question.Question
			case "literal-backslashes":
				question.Question = strings.Repeat(`\u2028\u2029`, 1000)
			case "mixed-separators":
				question.Question = strings.Repeat(`\u2028`+"\u2028"+`\u2029`+"\u2029", 1000)
				renderedQuestion = strings.Repeat(`\\u2028`+"\u2028"+`\\u2029`+"\u2029", 1000)
			}
			wire := func() []byte {
				digest, err := native.PromptCommitment(instance, generation, thread, response.Prompt.Event)
				if err != nil {
					t.Fatal("prompt commitment")
				}
				response.Prompt.FullPromptSHA256 = digest
				value := map[string]any{"protocol": response.Protocol, "operation": response.Operation, "requestKey": response.RequestKey,
					"binding": response.Binding, "incarnation": response.Incarnation, "epoch": response.Epoch, "status": response.Status,
					"nativeRevision": response.NativeRevision, "nativePatchSha256": response.NativePatchSHA256, "prompt": response.Prompt, "lifecycle": response.Lifecycle}
				var b bytes.Buffer
				encoder := json.NewEncoder(&b)
				encoder.SetEscapeHTML(false)
				if encoder.Encode(value) != nil {
					t.Fatal("wire fixture")
				}
				raw := bytes.TrimSuffix(b.Bytes(), []byte{'\n'})
				if renderedQuestion != "" {
					quoted, err := json.Marshal(question.Question)
					if err != nil {
						t.Fatal("quoted fixture")
					}
					// Fixed known field replacement is independent of the product's
					// escape walk, including literal backslashes beside real runes.
					old := append([]byte(`"question":`), quoted...)
					next := []byte(`"question":"` + renderedQuestion + `"`)
					if bytes.Count(raw, old) != 1 {
						t.Fatal("fixed question fixture")
					}
					raw = bytes.Replace(raw, old, next, 1)
				}
				return raw
			}
			raw := wire()
			if kind == "exact-limit" || kind == "over-limit" {
				target := native.MaxPayload
				if kind == "over-limit" {
					target++
				}
				question.Question += strings.Repeat("x", target-len(raw))
				raw = wire()
				if len(raw) != target {
					t.Fatal("exact payload fixture")
				}
			} else if kind == "html" || kind == "line-separator" || kind == "paragraph-separator" {
				escaped, err := json.Marshal(response.Prompt)
				if err != nil || len(escaped) <= native.MaxPayload {
					t.Fatal("escaped expansion fixture")
				}
			}
			_, admitted := native.DecodeResponse(raw, request, s.ready.Source, nil)
			frame, err := encode(response, request, s.ready.Source, nil)
			if kind == "over-limit" {
				if admitted == nil || err == nil || frame != nil {
					t.Fatal("oversized response accepted")
				}
				return
			}
			if admitted != nil || err != nil || len(frame) != len(raw)+4 {
				t.Fatal("valid bounded observation rejected")
			}
			body, err := native.Unframe(frame)
			if err != nil || !bytes.Equal(body, raw) || len(body) > native.MaxPayload || bytes.HasSuffix(body, []byte{'\n'}) {
				t.Fatal("wire bytes or bound changed")
			}
			decoded, err := native.DecodeResponse(body, request, s.ready.Source, nil)
			if err != nil || decoded.Prompt == nil || decoded.Prompt.Event.Questions[0].Question != question.Question {
				t.Fatal("separator or literal backslash text changed")
			}
		})
	}
}

func TestConnectionSharedCutoffPrecedesNativeForward(t *testing.T) {
	for _, kind := range []string{"before", "at", "after"} {
		t.Run(kind, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, _, request, response := prepared(t)
				cutoff := s.activeSharedEnd()
				clock := s.sharedLast
				s.sharedClock = func() (int64, error) { return clock, nil }
				calls, idleCalls := 0, 0
				forward := s.connectionForward(cutoff, func() error { return nil }, func(context.Context, native.Request, *native.Request) (native.Response, error) {
					calls++
					return response, nil
				})
				frame, done, err := s.exchange(context.Background(), requestBytes(t, request), forward, func(string) error {
					idleCalls++
					clock = cutoff
					if kind == "before" {
						clock--
					} else if kind == "after" {
						clock++
					}
					return nil
				})
				if idleCalls != 1 || s.activeSharedEnd() <= cutoff {
					t.Fatal("earlier connection cutoff fixture")
				}
				if kind == "before" {
					if err != nil || !done || len(frame) == 0 || calls != 1 || s.recovered == nil {
						t.Fatal("in-budget connection refused")
					}
				} else if !errors.Is(err, refused) || done || frame != nil || calls != 0 || s.recovered != nil || !s.uncertain {
					t.Fatal("expired connection reached native")
				}
			})
		})
	}
}

func TestIndeterminateNativeReceiptDoesNotRecover(t *testing.T) {
	s, original, request, response := prepared(t)
	response.Receipt.Outcome = "indeterminate"
	response.Receipt.Entered = true
	response.Receipt.Code = "receipt_missing"
	encoded, err := encode(response, request, s.ready.Source, &original)
	if err != nil {
		t.Fatal("valid indeterminate response fixture")
	}
	body, err := native.Unframe(encoded)
	if err != nil {
		t.Fatal("indeterminate frame fixture")
	}
	decoded, err := native.DecodeResponse(body, request, s.ready.Source, &original)
	if err != nil || decoded.Receipt == nil || decoded.Receipt.Outcome != "indeterminate" {
		t.Fatal("indeterminate response did not reach scenario policy")
	}
	calls, idleCalls := 0, 0
	frame, done, err := s.exchange(context.Background(), requestBytes(t, request), func(context.Context, native.Request, *native.Request) (native.Response, error) {
		calls++
		return response, nil
	}, func(string) error { idleCalls++; return nil })
	if !errors.Is(err, refused) || done || frame != nil || calls != 1 || idleCalls != 1 || s.recovered != nil || !s.uncertain || !s.failed {
		t.Fatal("indeterminate receipt settled")
	}
}

func TestActiveSharedEndCapsRemainingScenarioBudget(t *testing.T) {
	for _, seconds := range []int64{3, 5, 120} {
		t.Run(strconv.FormatInt(seconds, 10), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, _, _ := fixture(t)
				s.sharedEnd = s.sharedLast + seconds*int64(time.Second)
				want := s.sharedLast + int64(5*time.Second)
				if seconds <= 5 {
					want = s.sharedEnd
				}
				if got := s.activeSharedEnd(); got != want || got > s.sharedEnd {
					t.Fatal("active shared cutoff extended")
				}
				// Advance only the controlled local sample after the shared clock is
				// read. The actual exchange must retain the earlier local deadline;
				// a new local sample here would incorrectly add these two seconds.
				localBefore := s.now()
				localNow := localBefore
				shared := s.sharedLast
				clockCalls, forwards := 0, 0
				s.now = func() time.Time { return localNow }
				s.sharedClock = func() (int64, error) {
					clockCalls++
					if clockCalls == 2 {
						localNow = localBefore.Add(2 * time.Second)
					}
					return shared, nil
				}
				_, request, response := fixture(t)
				wantDeadline := localBefore.Add(time.Duration(want - shared))
				frame, done, err := s.exchange(context.Background(), requestBytes(t, request), func(ctx context.Context, _ native.Request, _ *native.Request) (native.Response, error) {
					forwards++
					deadline, ok := ctx.Deadline()
					if !ok || !deadline.Equal(wantDeadline) || ctx.Err() != nil {
						t.Fatal("shared budget renewed by a later local sample")
					}
					return response, nil
				}, nil)
				if err != nil || done || len(frame) == 0 || forwards != 1 || clockCalls != 3 {
					t.Fatal("in-budget delayed sample did not reach successful forwarding")
				}
				// The original local scenario end is also a hard cap even when its
				// remaining duration is shorter than the shared-clock allowance.
				s.end = localNow.Add(time.Second)
				deadline, cutoff, err := s.activeDeadline(context.Background())
				if err != nil || !deadline.Equal(s.end) || cutoff != want {
					t.Fatal("original local end was widened")
				}
			})
		})
	}
}

func TestPublicationPendingMarkerRefusesAfterDescriptorRelease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		root := privateStoreRoot(t)
		store, err := openStore(root)
		if err != nil {
			t.Fatal("store")
		}
		defer store.close(nil)
		if store.publish("app-proxy-ready.json", map[string]any{"status": "ready"}, time.Now().Add(time.Second)) != nil {
			t.Fatal("positive closed publication")
		}
		name := "app-proxy-answer.json"
		pending := "." + name + ".pending"
		value := map[string]any{"status": "passed"}
		want, err := json.Marshal(value)
		if err != nil {
			t.Fatal("late close record fixture")
		}
		closed := 0
		ops := publicationOps{link: linkAt, unlink: unlinkAt, sync: unix.Fsync, close: func(f *os.File) error {
			closed++
			defer f.Close()
			if !store.absent(pending) {
				t.Fatal("late close reached before pending unlink")
			}
			got, err := store.read(name)
			if err != nil || !bytes.Equal(got, want) {
				t.Fatal("late close reached before final record readback")
			}
			fd := int(f.Fd())
			if f.Close() != nil {
				t.Fatal("real created descriptor close")
			}
			var st unix.Stat_t
			if !errors.Is(unix.Fstat(fd, &st), unix.EBADF) {
				t.Fatal("created descriptor retained")
			}
			return unix.EIO
		}}
		// The real close happens before the synthetic error. The publisher must
		// automatically retain its existing refusal marker without adopting a PID,
		// released descriptor or inode number.
		if store.publishWith(name, value, time.Now().Add(time.Second), ops) == nil || closed != 1 {
			t.Fatal("late close refusal not reached")
		}
		got, err := os.ReadFile(filepath.Join(root, name))
		if err != nil || !bytes.Equal(got, want) {
			t.Fatal("late close recovery changed the final record")
		}
		var before, after unix.Stat_t
		if statAt(store.fd, pending, &before, atSymlinkNoFollow) != nil || store.retainPublicationPending(pending) != nil || statAt(store.fd, pending, &after, atSymlinkNoFollow) != nil || stamp(before) != stamp(after) {
			t.Fatal("existing pending marker was modified")
		}
		reopened, err := openStore(root)
		if err != nil {
			t.Fatal("reopen store")
		}
		defer reopened.close(nil)
		if got, err := reopened.read(name); err == nil || got != nil {
			t.Fatal("failed-close record remained admitted")
		}
	})
}

// The returned descriptor is transferred only by an explicit successful accept
// callback. Cleanup never closes a descriptor that the adapter already owns.
func acceptedPairFixture(t *testing.T) (int, *bool) {
	t.Helper()
	pair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_NONBLOCK|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal("accepted pair fixture")
	}
	transferred := false
	peer := os.NewFile(uintptr(pair[1]), "accepted-pair-peer")
	t.Cleanup(func() {
		if !transferred {
			if err := unix.Close(pair[0]); err != nil {
				t.Error("untransferred fixture close")
			}
		}
		if err := peer.Close(); err != nil {
			t.Error("accepted peer fixture close")
		}
	})
	return pair[0], &transferred
}

func TestAcceptBudget(t *testing.T) {
	for _, kind := range []string{"answer_at_104", "answer_at_106", "return_at_106", "conversion_at_106", "wait_rearms_at_150", "interrupted_rearms_at_150", "conversion_local_at_106", "conversion_shared_at_106"} {
		t.Run(kind, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, observe, response := fixture(t)
				clock, start := int64(100*time.Second), s.now()
				s.now = func() time.Time {
					if kind == "conversion_shared_at_106" {
						return start
					}
					return start.Add(time.Duration(clock - int64(100*time.Second)))
				}
				s.sharedClock = func() (int64, error) {
					if kind == "conversion_local_at_106" {
						return int64(100 * time.Second), nil
					}
					return clock, nil
				}
				for i := 0; i < 2; i++ {
					if _, done, err := s.exchange(context.Background(), requestBytes(t, observe), func(context.Context, native.Request, *native.Request) (native.Response, error) { return response, nil }, nil); err != nil || done {
						t.Fatal("observation setup")
					}
				}
				fd, transferred := acceptedPairFixture(t)
				accepts, closes, reads := 0, 0, 0
				var temporary *os.File
				var converted net.Conn
				ops := acceptOps{
					accept: func(listener, flags int) (int, unix.Sockaddr, error) {
						accepts++
						if listener != 73 || flags != unix.SOCK_NONBLOCK|unix.SOCK_CLOEXEC || *transferred {
							t.Fatal("exact nonblocking accept fixture")
						}
						if accepts == 1 && kind == "wait_rearms_at_150" {
							return -1, nil, unix.EAGAIN
						}
						if accepts == 1 && kind == "interrupted_rearms_at_150" {
							clock = int64(150 * time.Second)
							return -1, nil, unix.EINTR
						}
						*transferred = true
						if kind == "return_at_106" {
							clock = int64(106 * time.Second)
						}
						return fd, nil, nil
					},
					convert: func(file *os.File) (net.Conn, error) {
						temporary = file
						var err error
						converted, err = net.FileConn(file)
						if kind == "conversion_at_106" || kind == "conversion_local_at_106" || kind == "conversion_shared_at_106" {
							clock = int64(106 * time.Second)
						}
						return converted, err
					},
					close: func(file *os.File) error { closes++; return file.Close() },
				}
				read := func(callback func(uintptr) bool) error {
					reads++
					if callback(73) {
						return nil
					}
					if kind != "wait_rearms_at_150" {
						t.Fatal("unexpected readiness wait")
					}
					clock = int64(150 * time.Second)
					if !callback(73) {
						t.Fatal("ready connection did not settle")
					}
					return nil
				}
				conn, end, cutoff, err := s.acceptConnection(context.Background(), read, ops)
				wantAccepts := 1
				if kind == "wait_rearms_at_150" || kind == "interrupted_rearms_at_150" {
					wantAccepts = 2
				}
				if accepts != wantAccepts || reads != 1 || closes != 1 || !*transferred || temporary == nil {
					t.Fatal("acceptance or temporary descriptor census")
				}
				if _, e := temporary.Stat(); !errors.Is(e, os.ErrClosed) {
					t.Fatal("temporary accepted descriptor remained open")
				}
				if kind == "return_at_106" || kind == "conversion_at_106" || kind == "conversion_local_at_106" || kind == "conversion_shared_at_106" {
					if !errors.Is(err, refused) || conn != nil || !end.IsZero() || cutoff != 0 || converted == nil || !errors.Is(converted.SetDeadline(start), net.ErrClosed) || s.counts.Answer != 0 || s.original != nil {
						t.Fatal("post-accept delay renewed the connection budget")
					}
					return
				}
				if err != nil || conn == nil {
					t.Fatal("accepted connection fixture")
				}
				defer conn.Close()
				acceptedAt := int64(100 * time.Second)
				if wantAccepts == 2 {
					acceptedAt = int64(150 * time.Second)
				}
				if cutoff != acceptedAt+int64(5*time.Second) || !end.Equal(start.Add(time.Duration(acceptedAt-int64(100*time.Second))+5*time.Second)) {
					t.Fatal("connection wait charged or acceptance cutoff changed")
				}
				clock = acceptedAt + int64(4*time.Second)
				if kind == "answer_at_106" {
					clock = acceptedAt + int64(6*time.Second)
				}
				answer := answerFor(s, observe)
				calls := 0
				forward := s.connectionForward(cutoff, func() error { return nil }, func(_ context.Context, request native.Request, original *native.Request) (native.Response, error) {
					calls++
					if request.Operation != "answer" || original != nil {
						t.Fatal("actual finite Answer fixture")
					}
					return native.Response{}, native.ErrUncertain
				})
				active, cancel := context.WithDeadline(context.Background(), end)
				defer cancel()
				frame, done, err := s.exchange(active, requestBytes(t, answer), forward, nil)
				if kind == "answer_at_106" {
					if !errors.Is(err, refused) || calls != 0 || frame != nil || done || s.uncertain || !s.failed {
						t.Fatal("expired accepted connection reached native Answer")
					}
				} else if err != nil || calls != 1 || frame != nil || done || !s.uncertain || s.failed || s.counts.Answer != 1 {
					t.Fatal("in-budget accepted connection did not forward once")
				}
			})
		})
	}
}

func TestAcceptCleanup(t *testing.T) {
	for _, kind := range []string{"conversion_fails", "conversion_returns_connection_with_error", "close_fails", "read_fails_after_accept", "accept_error_owns_no_descriptor"} {
		t.Run(kind, func(t *testing.T) {
			s, _, _ := fixture(t)
			fd, transferred := acceptedPairFixture(t)
			cause := errors.New("controlled-accept-custody-error")
			closes, converts := 0, 0
			var temporary *os.File
			var converted net.Conn
			ops := acceptOps{
				accept: func(int, int) (int, unix.Sockaddr, error) {
					if kind == "accept_error_owns_no_descriptor" {
						if fd <= 2 {
							t.Fatal("owned error fixture must not use a standard descriptor")
						}
						return fd, nil, cause
					}
					*transferred = true
					return fd, nil, nil
				},
				convert: func(file *os.File) (net.Conn, error) {
					converts++
					if kind == "conversion_fails" {
						return nil, cause
					}
					var err error
					converted, err = net.FileConn(file)
					if err != nil {
						return converted, err
					}
					if kind == "conversion_returns_connection_with_error" {
						return converted, cause
					}
					return converted, nil
				},
				close: func(file *os.File) error {
					closes++
					temporary = file
					err := file.Close()
					if kind == "close_fails" {
						return errors.Join(err, cause)
					}
					return err
				},
			}
			read := func(callback func(uintptr) bool) error {
				if !callback(73) {
					t.Fatal("failure fixture unexpectedly waited")
				}
				if kind == "read_fails_after_accept" {
					return cause
				}
				return nil
			}
			conn, end, cutoff, err := s.acceptConnection(context.Background(), read, ops)
			if !errors.Is(err, refused) || !errors.Is(err, cause) || conn != nil || !end.IsZero() || cutoff != 0 {
				t.Fatal("acceptance failure or cleanup error was lost")
			}
			if kind == "accept_error_owns_no_descriptor" {
				if closes != 0 || converts != 0 || *transferred {
					t.Fatal("error-return descriptor treated as owned")
				}
				var stillOpen unix.Stat_t
				if unix.Fstat(fd, &stillOpen) != nil {
					t.Fatal("untransferred error-return descriptor was closed")
				}
				return
			}
			wantConverts := 1
			if kind == "read_fails_after_accept" {
				wantConverts = 0
			}
			if closes != 1 || converts != wantConverts || temporary == nil || !*transferred {
				t.Fatal("owned accepted descriptor cleanup census")
			}
			if _, e := temporary.Stat(); !errors.Is(e, os.ErrClosed) {
				t.Fatal("temporary accepted descriptor leaked")
			}
			if kind == "close_fails" && converted == nil {
				t.Fatal("close failure fixture did not produce a converted connection")
			}
			if converted != nil && !errors.Is(converted.SetDeadline(time.Now()), net.ErrClosed) {
				t.Fatal("converted accepted connection leaked")
			}
		})
	}
}

func TestPollableAccept(t *testing.T) {
	root := privateStoreRoot(t)
	listener, err := listenPrivateUnix(filepath.Join(root, "accept.sock"))
	if err != nil {
		t.Fatal("listener fixture")
	}
	defer listener.Close()
	listener.SetUnlinkOnClose(false)
	file, err := listener.File()
	if err != nil {
		t.Fatal("owned listener duplicate")
	}
	defer file.Close()
	raw, err := file.SyscallConn()
	if err != nil {
		t.Fatal("pollable listener raw connection")
	}
	checkNonblocking := func() {
		nonblocking := false
		err := raw.Control(func(fd uintptr) {
			flags, _, errno := unix.Syscall(unix.SYS_FCNTL, fd, unix.F_GETFL, 0)
			nonblocking = errno == 0 && flags&unix.O_NONBLOCK != 0
		})
		if err != nil || !nonblocking {
			t.Fatal("listener flags unavailable or blocking")
		}
	}
	checkNonblocking()
	var client *net.UnixConn
	defer func() {
		if client != nil {
			if err := client.Close(); err != nil {
				t.Error("queued local client close")
			}
		}
	}()
	attempts := 0
	accept := func(fd, flags int) (int, unix.Sockaddr, error) {
		attempts++
		accepted, address, err := unix.Accept4(fd, flags)
		if attempts == 1 {
			if err != unix.EAGAIN {
				t.Error("empty listener must require readiness")
				return accepted, address, err
			}
			var dialErr error
			client, dialErr = net.DialUnix("unix", nil, &net.UnixAddr{Name: filepath.Join(root, "accept.sock"), Net: "unix"})
			if dialErr != nil {
				return -1, nil, dialErr
			}
		}
		return accepted, address, err
	}
	s, _, _ := fixture(t)
	if file.SetReadDeadline(time.Now().Add(5*time.Second)) != nil {
		t.Fatal("pollable listener deadline")
	}
	conn, end, cutoff, err := s.acceptConnection(context.Background(), raw.Read, acceptOps{accept: accept, convert: net.FileConn, close: (*os.File).Close})
	if err != nil || conn == nil || end.IsZero() || cutoff != int64(105*time.Second) || attempts != 2 || client == nil {
		t.Fatal("actual pollable listener acceptance")
	}
	defer conn.Close()
	checkNonblocking()
}

func TestAcceptContext(t *testing.T) {
	for _, kind := range []string{"canceled", "deadline"} {
		t.Run(kind, func(t *testing.T) {
			s, _, _ := fixture(t)
			ctx, cancel := context.WithCancel(context.Background())
			want := context.Canceled
			if kind == "deadline" {
				cancel()
				ctx, cancel = context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
				want = context.DeadlineExceeded
			} else {
				cancel()
			}
			defer cancel()
			accepts, converts, closes := 0, 0, 0
			read := func(callback func(uintptr) bool) error {
				if !callback(73) {
					t.Fatal("ended scenario waited for a connection")
				}
				return nil
			}
			ops := acceptOps{
				accept:  func(int, int) (int, unix.Sockaddr, error) { accepts++; return -1, nil, refused },
				convert: func(*os.File) (net.Conn, error) { converts++; return nil, refused },
				close:   func(*os.File) error { closes++; return refused },
			}
			conn, end, cutoff, err := s.acceptConnection(ctx, read, ops)
			if !errors.Is(err, refused) || !errors.Is(err, want) || conn != nil || !end.IsZero() || cutoff != 0 || accepts != 0 || converts != 0 || closes != 0 {
				t.Fatal("ended scenario reached accept or descriptor cleanup")
			}
		})
	}
}

func TestAcceptRetryCaps(t *testing.T) {
	for _, kind := range []string{"within", "local-end"} {
		t.Run(kind, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, observe, response := fixture(t)
				clock, start := int64(100*time.Second), s.now()
				s.now = func() time.Time { return start.Add(time.Duration(clock - int64(100*time.Second))) }
				s.sharedClock = func() (int64, error) { return clock, nil }
				s.sharedEnd = int64(153 * time.Second)
				s.end = start.Add(52 * time.Second)
				for i := 0; i < 2; i++ {
					if _, done, err := s.exchange(context.Background(), requestBytes(t, observe), func(context.Context, native.Request, *native.Request) (native.Response, error) { return response, nil }, nil); err != nil || done {
						t.Fatal("observation setup")
					}
				}
				fd, transferred := acceptedPairFixture(t)
				accepts, closes := 0, 0
				var temporary *os.File
				ops := acceptOps{
					accept: func(listener, flags int) (int, unix.Sockaddr, error) {
						accepts++
						if listener != 73 || flags != unix.SOCK_NONBLOCK|unix.SOCK_CLOEXEC || *transferred {
							t.Fatal("exact retry fixture")
						}
						if accepts == 1 {
							if clock != int64(100*time.Second) {
								t.Fatal("first retry clock")
							}
							return -1, nil, unix.EAGAIN
						}
						if accepts != 2 || clock != int64(150*time.Second) {
							t.Fatal("successful retry clock")
						}
						*transferred = true
						return fd, nil, nil
					},
					convert: func(file *os.File) (net.Conn, error) { temporary = file; return net.FileConn(file) },
					close:   func(file *os.File) error { closes++; return file.Close() },
				}
				read := func(callback func(uintptr) bool) error {
					if callback(73) {
						t.Fatal("empty accept did not rearm")
					}
					clock = int64(150 * time.Second)
					if !callback(73) {
						t.Fatal("ready retry did not settle")
					}
					return nil
				}
				conn, end, cutoff, err := s.acceptConnection(context.Background(), read, ops)
				if err != nil || conn == nil || accepts != 2 || closes != 1 || !*transferred || temporary == nil {
					t.Fatal("retry acceptance fixture")
				}
				defer conn.Close()
				if _, err := temporary.Stat(); !errors.Is(err, os.ErrClosed) {
					t.Fatal("retry temporary descriptor remained open")
				}
				if !end.Equal(start.Add(52*time.Second)) || cutoff != int64(153*time.Second) || end.Sub(s.now()) != 2*time.Second || cutoff-clock != int64(3*time.Second) {
					t.Fatal("retry did not preserve the nearer local cap")
				}
				clock = int64(151 * time.Second)
				if kind == "local-end" {
					clock = int64(152 * time.Second)
				}
				if clock >= cutoff {
					t.Fatal("local expiry fixture exhausted the shared budget")
				}
				calls := 0
				forward := s.connectionForward(cutoff, func() error { return nil }, func(_ context.Context, request native.Request, original *native.Request) (native.Response, error) {
					calls++
					if request.Operation != "answer" || original != nil {
						t.Fatal("finite retry Answer")
					}
					return native.Response{}, native.ErrUncertain
				})
				active, cancel := context.WithDeadline(context.Background(), end)
				defer cancel()
				frame, done, err := s.exchange(active, requestBytes(t, answerFor(s, observe)), forward, nil)
				if kind == "local-end" {
					if !errors.Is(err, refused) || calls != 0 || frame != nil || done || s.uncertain || !s.failed || s.counts.Answer != 0 || s.original != nil {
						t.Fatal("local expiry reached native Answer despite the remaining shared budget")
					}
				} else if err != nil || calls != 1 || frame != nil || done || !s.uncertain || s.failed || s.counts.Answer != 1 {
					t.Fatal("in-budget retry did not forward exactly once")
				}
			})
		})
	}
}
