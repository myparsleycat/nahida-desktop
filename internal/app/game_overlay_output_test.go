package app

import (
	"context"
	"reflect"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"nahida.live/desktop/internal/gamelink"
)

type recordingLinks struct {
	mu     sync.Mutex
	sent   []gamelink.Message
	refuse map[uint32]string // texture handles the DLL refuses, with the error code
	// transient counts the requests of a texture handle that still time out, as while the game does not Present.
	transient      map[uint32]int
	textureBlocked <-chan struct{}
	got            chan struct{}
}

func (l *recordingLinks) States() []gamelink.State             { return nil }
func (l *recordingLinks) Subscribe(gamelink.Subscriber) func() { return func() {} }

func (l *recordingLinks) RequestSession(
	ctx context.Context,
	_ gamelink.SessionID,
	msg gamelink.Message,
) (gamelink.Message, error) {
	l.record(msg)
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

func (l *recordingLinks) SendSession(_ context.Context, _ gamelink.SessionID, msg gamelink.Message) error {
	l.record(msg)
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
	)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		out.run(ctx)
	}()

	kmt := overlayTexture{kind: gamelink.OverlayTextureKMT, handle: 5, width: 640, height: 360}
	out.setFrame(kmt, 1)
	got := links.wait(t, 2)
	want := []gamelink.Message{
		gamelink.OverlaySetTexture{Kind: gamelink.OverlayTextureKMT, Handle: 5, Width: 640, Height: 360},
		gamelink.OverlayFrame{Seq: 1},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("sent %#v, want %#v", got, want)
	}

	out.setFrame(kmt, 2)
	if got := links.wait(t, 1); !reflect.DeepEqual(got[2], gamelink.OverlayFrame{Seq: 2}) {
		t.Fatalf("second frame sent %#v, want only OverlayFrame 2", got[2:])
	}

	refused := overlayTexture{kind: gamelink.OverlayTextureKMT, handle: 7, width: 640, height: 360}
	out.setFrame(refused, 3)
	links.wait(t, 1)
	select {
	case <-mismatch:
	case <-time.After(5 * time.Second):
		t.Fatal("shared section fallback was not requested")
	}
	// The capture request makes the output run again while the refused texture is still the newest one.
	out.setFrame(refused, 4)
	out.setCapture(true)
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
}

func TestOverlayOutputRetriesTimedOutTexture(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		links := &recordingLinks{transient: map[uint32]int{5: 1}, got: make(chan struct{}, 64)}
		out := newOverlayOutput(
			links,
			gamelink.SessionID{PID: 42, Generation: 1},
			func(error, string, map[string]any) {},
			nil,
		)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go out.run(ctx)

		kmt := overlayTexture{kind: gamelink.OverlayTextureKMT, handle: 5, width: 640, height: 360}
		out.setFrame(kmt, 1)
		links.wait(t, 1)
		out.setFrame(kmt, 2)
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
					func(error, string, map[string]any) {}, nil,
				)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				go out.run(ctx)

				out.setCapture(true)
				links.wait(t, 1)
				out.setFrame(overlayTexture{kind: gamelink.OverlayTextureKMT, handle: 5, width: 640, height: 360}, 1)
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
		out.setFrame(section, 1)
		links.wait(t, 1)
		out.resetTexture(false)
		out.setFrame(section, 2)
		synctest.Wait()

		set := gamelink.OverlaySetTexture{
			Kind: gamelink.OverlayTextureSection, Section: "overlay-test", Width: 640, Height: 360,
		}
		if got, want := links.messages(), []gamelink.Message{set, set}; !reflect.DeepEqual(got, want) {
			t.Fatalf("sent %#v, want %#v", got, want)
		}
	})
}
