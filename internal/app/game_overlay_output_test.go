package app

import (
	"context"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"nahida.live/desktop/internal/gamelink"
)

type recordingLinks struct {
	mu     sync.Mutex
	sent   []gamelink.Message
	refuse map[uint32]string // texture handles the DLL refuses, with the error code
	// refuseSection counts the shared sections the DLL refuses to open.
	refuseSection map[string]int
	// transient counts the requests of a texture handle that still time out, as while the game does not Present.
	transient      map[uint32]int
	textureBlocked <-chan struct{}
	// captureBlocked holds capture requests until it is closed.
	captureBlocked <-chan struct{}
	// send, when set, runs for each SendSession message after it is recorded.
	send func(context.Context, gamelink.Message) error
	got  chan struct{}
}

func (l *recordingLinks) States() []gamelink.State             { return nil }
func (l *recordingLinks) Subscribe(gamelink.Subscriber) func() { return func() {} }

func (l *recordingLinks) RequestSession(
	ctx context.Context,
	_ gamelink.SessionID,
	msg gamelink.Message,
) (gamelink.Message, error) {
	l.record(msg)
	if _, ok := msg.(gamelink.OverlayCapture); ok && l.captureBlocked != nil {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-l.captureBlocked:
		}
	}
	if set, ok := msg.(gamelink.OverlaySetTexture); ok {
		if l.textureBlocked != nil {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-l.textureBlocked:
			}
		}
		if code, refused := l.refuse[set.Handle]; refused {
			return nil, &gamelink.RemoteError{Code: code}
		}
		if set.Kind == gamelink.OverlayTextureSection && l.refuseSection[set.Section] > 0 {
			l.refuseSection[set.Section]--
			return nil, &gamelink.RemoteError{Code: gamelink.ErrorOverlayOpenFailed}
		}
		l.mu.Lock()
		timedOut := l.transient[set.Handle] > 0
		if timedOut {
			l.transient[set.Handle]--
		}
		l.mu.Unlock()
		if timedOut {
			return nil, context.DeadlineExceeded
		}
		return gamelink.OverlayTextureSet{}, nil
	}
	return gamelink.OverlayCaptured{}, nil
}

func (l *recordingLinks) SendSession(ctx context.Context, _ gamelink.SessionID, msg gamelink.Message) error {
	l.record(msg)
	if l.send != nil {
		return l.send(ctx, msg)
	}
	return nil
}

func (l *recordingLinks) record(msg gamelink.Message) {
	l.mu.Lock()
	l.sent = append(l.sent, msg)
	l.mu.Unlock()
	l.got <- struct{}{}
}

func (l *recordingLinks) wait(t *testing.T, n int) []gamelink.Message {
	t.Helper()
	for range n {
		select {
		case <-l.got:
		case <-time.After(5 * time.Second):
			t.Fatalf("waited for %d messages, got %v", n, l.messages())
		}
	}
	return l.messages()
}

func (l *recordingLinks) messages() []gamelink.Message {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]gamelink.Message(nil), l.sent...)
}

// The DLL copies a frame only from the texture it opened, so a frame must follow the texture's acceptance, and a
// texture it refused must not be requested again for every frame drawn into it.
func TestOverlayOutputOrdersTextureAndFrames(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		links := &recordingLinks{
			refuse: map[uint32]string{7: gamelink.ErrorOverlayOpenFailed}, got: make(chan struct{}, 64),
		}
		mismatch := make(chan struct{}, 1)
		out := newOverlayOutput(
			links,
			gamelink.SessionID{PID: 42, Generation: 1},
			func(error, string, map[string]any) {},
			func() {
				select {
				case mismatch <- struct{}{}:
				default:
				}
			},
			nil,
		)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan struct{})
		go func() {
			defer close(done)
			out.run(ctx)
		}()

		kmt := overlayTexture{kind: gamelink.OverlayTextureKMT, handle: 5, width: 640, height: 360}
		out.setFrame(kmt, 1, 0)
		got := links.wait(t, 2)
		want := []gamelink.Message{
			gamelink.OverlaySetTexture{Kind: gamelink.OverlayTextureKMT, Handle: 5, Width: 640, Height: 360},
			gamelink.OverlayFrame{Seq: 1},
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("sent %#v, want %#v", got, want)
		}

		out.setFrame(kmt, 2, 0)
		if got := links.wait(t, 1); !reflect.DeepEqual(got[2], gamelink.OverlayFrame{Seq: 2}) {
			t.Fatalf("second frame sent %#v, want only OverlayFrame 2", got[2:])
		}

		refused := overlayTexture{kind: gamelink.OverlayTextureKMT, handle: 7, width: 640, height: 360}
		out.setFrame(refused, 3, 0)
		links.wait(t, 1)
		select {
		case <-mismatch:
		case <-time.After(5 * time.Second):
			t.Fatal("shared section fallback was not requested")
		}
		// A newer frame into the refused texture must not ask for it again.
		out.setFrame(refused, 4, 0)
		out.setCapture(true)
		synctest.Wait()
		links.wait(t, 1)
		out.finish()
		<-done
		got = links.messages()
		want = []gamelink.Message{
			gamelink.OverlayCapture{Capture: true},
			gamelink.OverlayCapture{Capture: false},
		}
		if !reflect.DeepEqual(got[4:], want) {
			t.Fatalf("after the refused texture sent %#v, want %#v", got[4:], want)
		}
		requests := 0
		for _, msg := range got {
			if set, ok := msg.(gamelink.OverlaySetTexture); ok && set.Handle == 7 {
				requests++
			}
		}
		if requests != 1 {
			t.Fatalf("refused texture requested %d times, want once", requests)
		}
	})
}

func TestOverlayOutputRetriesTimedOutTexture(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		links := &recordingLinks{transient: map[uint32]int{5: 1}, got: make(chan struct{}, 64)}
		out := newOverlayOutput(
			links,
			gamelink.SessionID{PID: 42, Generation: 1},
			func(error, string, map[string]any) {},
			nil,
			nil,
		)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go out.run(ctx)

		kmt := overlayTexture{kind: gamelink.OverlayTextureKMT, handle: 5, width: 640, height: 360}
		out.setFrame(kmt, 1, 0)
		links.wait(t, 1)
		out.setFrame(kmt, 2, 0)
		synctest.Wait()
		if got := links.messages(); len(got) != 1 {
			t.Fatalf("frame woke the output before the retry deadline: %v", got)
		}

		set := gamelink.OverlaySetTexture{Kind: gamelink.OverlayTextureKMT, Handle: 5, Width: 640, Height: 360}
		want := []gamelink.Message{set, set, gamelink.OverlayFrame{Seq: 2}}
		if got := links.wait(t, 2); !reflect.DeepEqual(got, want) {
			t.Fatalf("sent %#v, want %#v", got, want)
		}
	})
}

// The DLL can end capture without a request, so reopening the panel while a turn-on is in flight must ask for
// capture again even though the answer to the in-flight request matches the current state.
func TestOverlayOutputRequestsCaptureAgainAfterEnded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		blocked := make(chan struct{})
		links := &recordingLinks{got: make(chan struct{}, 16), captureBlocked: blocked}
		out := newOverlayOutput(
			links, gamelink.SessionID{PID: 42, Generation: 1},
			func(error, string, map[string]any) {}, nil, nil,
		)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go out.run(ctx)

		out.setCapture(true)
		links.wait(t, 1)
		// The DLL ended capture while the turn-on was in flight, and the panel reopened before its answer.
		out.setCapture(false)
		out.setCapture(true)
		close(blocked)
		want := []gamelink.Message{gamelink.OverlayCapture{Capture: true}}
		if got := links.wait(t, 1); !reflect.DeepEqual(got[1:], want) {
			t.Fatalf("after the ended capture sent %#v, want %#v", got[1:], want)
		}
	})
}

func TestOverlayCaptureReleaseDoesNotWaitForTexture(t *testing.T) {
	for _, name := range []string{"request in flight", "retry backoff"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				links := &recordingLinks{got: make(chan struct{}, 16)}
				attempts := 1
				if name == "request in flight" {
					links.textureBlocked = make(chan struct{})
				} else {
					attempts = 4
					links.transient = map[uint32]int{5: attempts}
				}
				out := newOverlayOutput(
					links, gamelink.SessionID{PID: 42, Generation: 1},
					func(error, string, map[string]any) {}, nil, nil,
				)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				go out.run(ctx)

				out.setCapture(true)
				links.wait(t, 1)
				out.setFrame(overlayTexture{kind: gamelink.OverlayTextureKMT, handle: 5, width: 640, height: 360}, 1, 0)
				links.wait(t, attempts)
				synctest.Wait()

				closedAt := time.Now()
				<-out.setCapture(false)
				if delay := time.Since(closedAt); delay != 0 {
					t.Fatalf("texture delivery delayed the capture release by %s", delay)
				}
			})
		})
	}
}

func TestOverlayOutputResendsTextureOnUnchangedSurface(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		links := &recordingLinks{got: make(chan struct{}, 64)}
		out := newOverlayOutput(
			links,
			gamelink.SessionID{PID: 42, Generation: 1},
			func(error, string, map[string]any) {},
			nil,
			nil,
		)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go out.run(ctx)

		section := overlayTexture{
			kind:    gamelink.OverlayTextureSection,
			section: "overlay-test",
			width:   640,
			height:  360,
		}
		out.setFrame(section, 1, 0)
		links.wait(t, 1)
		out.resetTexture(false)
		out.setFrame(section, 2, 0)
		synctest.Wait()

		set := gamelink.OverlaySetTexture{
			Kind: gamelink.OverlayTextureSection, Section: "overlay-test", Width: 640, Height: 360,
		}
		if got, want := links.messages(), []gamelink.Message{set, set}; !reflect.DeepEqual(got, want) {
			t.Fatalf("sent %#v, want %#v", got, want)
		}
	})
}

// A shared section the DLL fails to open is tried again after the retry delay, since no new surface or frame may
// arrive to reset it and the overlay would otherwise stay undrawn for the session.
func TestOverlayOutputRetriesRefusedSection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		links := &recordingLinks{
			refuseSection: map[string]int{"overlay-test": 1}, got: make(chan struct{}, 64),
		}
		out := newOverlayOutput(
			links,
			gamelink.SessionID{PID: 42, Generation: 1},
			func(error, string, map[string]any) {},
			nil,
			nil,
		)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go out.run(ctx)

		section := overlayTexture{
			kind: gamelink.OverlayTextureSection, section: "overlay-test", width: 640, height: 360,
		}
		out.setFrame(section, 1, 0)
		links.wait(t, 1)
		synctest.Wait()
		if got := links.messages(); len(got) != 1 {
			t.Fatalf("refused section was requested again before the retry deadline: %v", got)
		}

		set := gamelink.OverlaySetTexture{
			Kind: gamelink.OverlayTextureSection, Section: "overlay-test", Width: 640, Height: 360,
		}
		if got, want := links.wait(t, 1), []gamelink.Message{set, set}; !reflect.DeepEqual(got, want) {
			t.Fatalf("sent %#v, want %#v", got, want)
		}
	})
}

// The DLL answers a texture it opened, which is what starts the HUD notices' time; the answer carries the version
// of the frame the texture was published with, and clearing the overlay is not a drawable state.
func TestOverlayOutputReportsAcceptedTexture(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		links := &recordingLinks{got: make(chan struct{}, 64)}
		accepted := make(chan uint64, 4)
		out := newOverlayOutput(
			links,
			gamelink.SessionID{PID: 42, Generation: 1},
			func(error, string, map[string]any) {},
			nil,
			func(version uint64) { accepted <- version },
		)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go out.run(ctx)

		kmt := overlayTexture{kind: gamelink.OverlayTextureKMT, handle: 5, width: 640, height: 360}
		out.setFrame(kmt, 1, 0)
		links.wait(t, 2)
		if version := <-accepted; version != 0 {
			t.Fatalf("accepted version %d, want 0", version)
		}

		// A new version published with a frame asks for the texture again, and only that send may be accepted.
		out.setFrame(kmt, 2, 1)
		links.wait(t, 2)
		if version := <-accepted; version != 1 {
			t.Fatalf("accepted version %d, want the republished frame's 1", version)
		}

		out.setFrame(overlayTexture{}, 0, 1)
		links.wait(t, 1)
		synctest.Wait()
		select {
		case version := <-accepted:
			t.Fatalf("clearing the overlay was accepted as version %d", version)
		default:
		}
	})
}

// A DLL that stopped reading the pipe must not hold the write gate for the session; the frame send times out and
// the connection is left failing, so the input state can be sent again.
func TestOverlayOutputBoundsFrameSend(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		links := &recordingLinks{got: make(chan struct{}, 64)}
		var sends atomic.Int32
		deadline := make(chan bool, 1)
		retried := make(chan struct{})
		links.send = func(ctx context.Context, msg gamelink.Message) error {
			if _, ok := msg.(gamelink.OverlayFrame); !ok {
				return nil
			}
			if sends.Add(1) == 1 {
				_, ok := ctx.Deadline()
				deadline <- ok
				<-ctx.Done()
				return ctx.Err()
			}
			close(retried)
			return gamelink.ErrNotConnected
		}
		out := newOverlayOutput(
			links,
			gamelink.SessionID{PID: 42, Generation: 1},
			func(error, string, map[string]any) {},
			nil,
			nil,
		)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan struct{})
		go func() {
			defer close(done)
			out.run(ctx)
		}()

		out.setFrame(overlayTexture{kind: gamelink.OverlayTextureKMT, handle: 5, width: 640, height: 360}, 1, 0)
		links.wait(t, 1)
		if ok := <-deadline; !ok {
			t.Fatal("frame sent without a deadline")
		}
		<-retried
		cancel()
		<-done

		if got := sends.Load(); got != 2 {
			t.Fatalf("sent %d frames, want the timed-out frame and one retry", got)
		}
	})
}
