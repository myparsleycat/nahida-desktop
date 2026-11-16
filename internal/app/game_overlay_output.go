package app

import (
	"context"
	"errors"
	"sync"
	"time"

	"nahida.live/desktop/internal/gamelink"
)

const (
	// gameOverlayRequestTimeout bounds one overlay request to the DLL, which answers at its next Present.
	gameOverlayRequestTimeout = 5 * time.Second
	// gameOverlayRetryDelay is the wait before a request that failed without the DLL refusing it is sent again.
	gameOverlayRetryDelay = time.Second
)

// overlayTexture is what the DLL is asked to draw; the zero value draws nothing.
type overlayTexture struct {
	kind          gamelink.OverlayTextureKind
	handle        uint32
	section       string
	width, height uint32
}

type overlayCaptureState struct {
	on     bool
	cursor gamelink.OverlayCursor
}

// overlayOutput sends the overlay state of one game to its DLL from its own goroutine, so the UI thread never
// waits for the game. Only the newest state is sent: a texture before the frames drawn into it, and a frame only
// once the DLL accepted its texture.
type overlayOutput struct {
	links  gameLinks
	pid    uint32
	report func(err error, stage string, fields map[string]any)
	// mismatch runs when the DLL cannot open a shared texture of Fairy's adapter.
	mismatch func()
	wake     chan struct{}

	mu       sync.Mutex
	texture  overlayTexture
	seq      uint64
	capture  overlayCaptureState
	finished bool
}

func newOverlayOutput(
	links gameLinks, pid uint32, report func(error, string, map[string]any), mismatch func(),
) *overlayOutput {
	return &overlayOutput{links: links, pid: pid, report: report, mismatch: mismatch, wake: make(chan struct{}, 1)}
}

func (out *overlayOutput) update(f func()) {
	out.mu.Lock()
	f()
	out.mu.Unlock()
	select {
	case out.wake <- struct{}{}:
	default:
	}
}

func (out *overlayOutput) setFrame(texture overlayTexture, seq uint64) {
	out.update(func() { out.texture, out.seq = texture, seq })
}

func (out *overlayOutput) setCapture(on bool) { out.update(func() { out.capture.on = on }) }

func (out *overlayOutput) setCursor(cursor gamelink.OverlayCursor) {
	out.update(func() { out.capture.cursor = cursor })
}

// finish asks the DLL to draw nothing and release the input, then stops the goroutine.
func (out *overlayOutput) finish() {
	out.update(func() { out.texture, out.capture.on, out.finished = overlayTexture{}, false, true })
}

func (out *overlayOutput) run(ctx context.Context) {
	var (
		sentTexture overlayTexture
		sentSeq     uint64
		sentCapture overlayCaptureState
		// failed is the texture the DLL refused; it is not sent again until the frame brings another one.
		failed      overlayTexture
		failedValid bool
		// retry fires once after a request failed for another reason, such as a game that did not Present in time.
		retry <-chan time.Time
	)
	for {
		out.mu.Lock()
		texture, seq, capture, finished := out.texture, out.seq, out.capture, out.finished
		out.mu.Unlock()
		retryNeeded := false

		// The cursor only matters while capturing, so a cursor change alone does not send a request.
		if capture.on != sentCapture.on || capture.on && capture.cursor != sentCapture.cursor {
			_, err := out.request(ctx, gamelink.OverlayCapture{Capture: capture.on, Cursor: capture.cursor})
			if ctx.Err() != nil {
				return
			}
			if err == nil {
				sentCapture = capture
			} else {
				out.report(err, "capture", map[string]any{"capture": capture.on})
				retryNeeded = true
			}
		}

		if texture != sentTexture && (!failedValid || texture != failed) {
			_, err := out.request(ctx, gamelink.OverlaySetTexture{
				Kind: texture.kind, Handle: texture.handle, Section: texture.section,
				Width: texture.width, Height: texture.height,
			})
			if ctx.Err() != nil {
				return
			}
			var remote *gamelink.RemoteError
			refused := errors.As(err, &remote) &&
				(remote.Code == gamelink.ErrorAdapterMismatch || remote.Code == gamelink.ErrorOverlayOpenFailed)
			switch {
			case err == nil:
				sentTexture, sentSeq, failedValid = texture, 0, false
			case refused:
				failed, failedValid = texture, true
			default:
				retryNeeded = true
			}
			if err != nil {
				out.report(err, "set-texture", map[string]any{
					"kind": texture.kind, "width": texture.width, "height": texture.height,
				})
			}
			if refused && remote.Code == gamelink.ErrorAdapterMismatch && texture.kind == gamelink.OverlayTextureKMT &&
				out.mismatch != nil {
				out.mismatch()
			}
		}

		if texture == sentTexture && texture.kind != gamelink.OverlayTextureNone && seq != sentSeq {
			if err := out.links.Send(ctx, out.pid, gamelink.OverlayFrame{Seq: seq}); err != nil {
				if ctx.Err() != nil {
					return
				}
				out.report(err, "frame", nil)
			}
			sentSeq = seq
		}

		// A finished output tries once: a game that dropped the link has dropped the overlay itself.
		if finished {
			return
		}
		if retryNeeded && retry == nil {
			retry = time.After(gameOverlayRetryDelay)
		}
		select {
		case <-ctx.Done():
			return
		case <-out.wake:
		case <-retry:
			retry = nil
		}
	}
}

func (out *overlayOutput) request(ctx context.Context, msg gamelink.Message) (gamelink.Message, error) {
	ctx, cancel := context.WithTimeout(ctx, gameOverlayRequestTimeout)
	defer cancel()
	return out.links.Request(ctx, out.pid, msg)
}
