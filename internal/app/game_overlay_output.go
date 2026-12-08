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
	gameOverlayRetryDelay    = time.Second
	gameOverlayMaxRetryDelay = 8 * time.Second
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

// overlayOutput sends the latest capture and texture state independently so a texture request cannot delay
// giving input back. A frame is sent only once the DLL accepted its texture.
type overlayOutput struct {
	links     gameLinks
	session   gamelink.SessionID
	report    func(err error, stage string, fields map[string]any)
	fallback  func()
	accepted  func(version uint64)
	frameWake chan struct{}
	inputWake chan struct{}
	finishing chan struct{}

	mu             sync.Mutex
	texture        overlayTexture
	seq            uint64
	surfaceVersion uint64
	// acceptedVersion is the version of the frame the texture belongs to; the DLL's answer reports it.
	acceptedVersion uint64
	capture         overlayCaptureState
	captureRelease  chan struct{}
	// captureEpoch advances when the overlay asks for a release: capture the DLL ended on its own leaves the last
	// acknowledgment stale, so the next turn-on must reach the DLL even when it matches that state.
	captureEpoch uint64
}

func newOverlayOutput(
	links gameLinks,
	session gamelink.SessionID,
	report func(error, string, map[string]any),
	fallback func(),
	accepted func(version uint64),
) *overlayOutput {
	return &overlayOutput{
		links: links, session: session, report: report, fallback: fallback, accepted: accepted,
		frameWake: make(chan struct{}, 1), inputWake: make(chan struct{}, 1), finishing: make(chan struct{}),
	}
}

func (out *overlayOutput) update(wake chan struct{}, f func()) {
	out.mu.Lock()
	f()
	out.mu.Unlock()
	select {
	case wake <- struct{}{}:
	default:
	}
}

// setFrame publishes a frame with the version whose acceptance starts its HUD notices' time. A new version asks
// the DLL to accept the texture again, so the answer belongs to the frame carrying the new notice.
func (out *overlayOutput) setFrame(texture overlayTexture, seq, version uint64) {
	out.update(out.frameWake, func() {
		if version != out.acceptedVersion {
			out.acceptedVersion = version
			out.surfaceVersion++
		}
		out.texture, out.seq = texture, seq
	})
}

func (out *overlayOutput) resetTexture(resized bool) {
	out.update(out.frameWake, func() {
		out.surfaceVersion++
		if resized {
			out.texture, out.seq = overlayTexture{}, 0
		}
	})
}

func (out *overlayOutput) setCapture(on bool) <-chan struct{} {
	var released chan struct{}
	if !on {
		released = make(chan struct{})
	}
	out.update(out.inputWake, func() {
		out.capture.on, out.captureRelease = on, released
		if !on {
			out.captureEpoch++
		}
	})
	return released
}

func (out *overlayOutput) setCursor(cursor gamelink.OverlayCursor) {
	out.update(out.inputWake, func() { out.capture.cursor = cursor })
}

// finish asks the DLL to draw nothing and release the input, then stops the workers.
func (out *overlayOutput) finish() {
	out.mu.Lock()
	out.texture, out.capture.on = overlayTexture{}, false
	close(out.finishing)
	out.mu.Unlock()
}

func (out *overlayOutput) run(ctx context.Context) {
	var workers sync.WaitGroup
	workers.Go(func() { out.runCapture(ctx) })
	out.runFrames(ctx)
	workers.Wait()
}

func (out *overlayOutput) runCapture(ctx context.Context) {
	timer := time.NewTimer(gameOverlayRetryDelay)
	timer.Stop()
	defer timer.Stop()
	backoff := gameOverlayRetryDelay
	var sent overlayCaptureState
	var sentEpoch uint64
	var retryAt time.Time
	var attempted bool
	known := true
	for ctx.Err() == nil {
		out.mu.Lock()
		capture, release, epoch := out.capture, out.captureRelease, out.captureEpoch
		finished := out.finished()
		out.mu.Unlock()

		if capture.on != attempted {
			attempted, retryAt, backoff = capture.on, time.Time{}, gameOverlayRetryDelay
		}
		if delay := time.Until(retryAt); !finished && delay > 0 {
			timer.Reset(delay)
			select {
			case <-ctx.Done():
				return
			case <-out.finishing:
			case <-out.inputWake:
			case <-timer.C:
			}
			timer.Stop()
			continue
		}

		if !known || epoch != sentEpoch ||
			capture.on != sent.on || capture.on && capture.cursor != sent.cursor {
			err := out.request(ctx, gamelink.OverlayCapture{Capture: capture.on, Cursor: capture.cursor})
			if overlayDisconnected(ctx, err) {
				return
			}
			known = err == nil
			if known {
				sent, sentEpoch, retryAt, backoff = capture, epoch, time.Time{}, gameOverlayRetryDelay
			} else {
				out.report(err, "capture", map[string]any{"capture": capture.on})
				retryAt = time.Now().Add(backoff)
				backoff = min(backoff*2, gameOverlayMaxRetryDelay)
			}
		}
		if known && release != nil && !capture.on {
			out.mu.Lock()
			if out.captureRelease == release {
				close(release)
				out.captureRelease = nil
			}
			out.mu.Unlock()
		}
		if finished {
			return
		}
		if !known {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-out.finishing:
		case <-out.inputWake:
		}
	}
}

// Read while holding mu to observe the final state together with the finish signal.
func (out *overlayOutput) finished() bool {
	select {
	case <-out.finishing:
		return true
	default:
		return false
	}
}

func (out *overlayOutput) runFrames(ctx context.Context) {
	timer := time.NewTimer(gameOverlayRetryDelay)
	timer.Stop()
	defer timer.Stop()
	backoff := gameOverlayRetryDelay
	var (
		sentTexture  overlayTexture
		sentSeq      uint64
		sentSurface  uint64
		textureKnown = true
		// failed is the texture the DLL refused. A different texture or a new surface can be tried.
		failed      overlayTexture
		failedValid bool
	)
	for ctx.Err() == nil {
		out.mu.Lock()
		texture, seq, surface, version := out.texture, out.seq, out.surfaceVersion, out.acceptedVersion
		finished := out.finished()
		out.mu.Unlock()

		retry := false
		if surface != sentSurface {
			sentSurface, failedValid, textureKnown = surface, false, false
		}
		if (!textureKnown || texture != sentTexture) && (!failedValid || texture != failed) {
			err := out.request(ctx, gamelink.OverlaySetTexture{
				Kind: texture.kind, Handle: texture.handle, Section: texture.section,
				Width: texture.width, Height: texture.height,
			})
			if overlayDisconnected(ctx, err) {
				return
			}
			var remote *gamelink.RemoteError
			refused := errors.As(err, &remote) &&
				(remote.Code == gamelink.ErrorAdapterMismatch || remote.Code == gamelink.ErrorOverlayOpenFailed)
			switch {
			case err == nil:
				sentTexture, sentSeq, failedValid, textureKnown = texture, 0, false, true
				if texture.kind != gamelink.OverlayTextureNone && out.accepted != nil {
					out.accepted(version)
				}
			case refused:
				failed, failedValid = texture, true
				// The DLL drops the previous texture before it tries to open this one.
				sentTexture, textureKnown = overlayTexture{}, true
				// A refused shared section is tried again with the retry backoff, since the DLL can fail to open
				// the mapping while the game is busy and no new surface may arrive to reset it.
				if texture.kind == gamelink.OverlayTextureSection {
					failedValid, retry = false, true
				}
			default:
				textureKnown, retry = false, true
			}
			if err != nil {
				out.report(err, "set-texture", map[string]any{
					"kind": texture.kind, "width": texture.width, "height": texture.height,
				})
			}
			if refused && texture.kind == gamelink.OverlayTextureKMT && out.fallback != nil {
				out.fallback()
			}
		}

		if textureKnown && texture == sentTexture && texture.kind == gamelink.OverlayTextureKMT && seq != sentSeq {
			err := out.send(ctx, gamelink.OverlayFrame{Seq: seq})
			if overlayDisconnected(ctx, err) {
				return
			}
			if err != nil {
				out.report(err, "frame", nil)
				retry = true
			} else {
				sentSeq = seq
			}
		}

		if finished {
			return
		}
		if retry {
			timer.Reset(backoff)
			backoff = min(backoff*2, gameOverlayMaxRetryDelay)
			select {
			case <-ctx.Done():
				return
			case <-out.finishing:
				timer.Stop()
			case <-timer.C:
			}
			continue
		}
		backoff = gameOverlayRetryDelay
		select {
		case <-ctx.Done():
			return
		case <-out.finishing:
		case <-out.frameWake:
		}
	}
}

func overlayDisconnected(ctx context.Context, err error) bool {
	return ctx.Err() != nil || errors.Is(err, gamelink.ErrNotConnected) || errors.Is(err, gamelink.ErrClosed)
}

func (out *overlayOutput) request(ctx context.Context, msg gamelink.Message) error {
	ctx, cancel := context.WithTimeout(ctx, gameOverlayRequestTimeout)
	defer cancel()
	_, err := out.links.RequestSession(ctx, out.session, msg)
	return err
}

// send bounds a frame the DLL does not answer, so a connection whose DLL stopped reading closes instead of
// holding the write gate every other message waits for.
func (out *overlayOutput) send(ctx context.Context, msg gamelink.Message) error {
	ctx, cancel := context.WithTimeout(ctx, gameOverlayRequestTimeout)
	defer cancel()
	return out.links.SendSession(ctx, out.session, msg)
}
