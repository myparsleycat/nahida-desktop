package ui

import (
	"errors"
	"testing"
	"testing/synctest"
)

func TestOverlayGameReadReportsFailureAfterFinalRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		view := &GameOverlay{shell: &Shell{}, panel: true, gameRetries: gameOverlayGameRetries - 1}
		defer view.stopGameRetry()
		readErr := errors.New("game lookup failed")

		view.finishGameRead(nil, readErr)
		if view.gameReadFailed {
			t.Fatal("showed the error screen while the last retry was scheduled")
		}
		if view.gameRetry == nil {
			t.Fatal("did not schedule the last retry")
		}
		view.stopGameRetry()
		if view.gameReadFailed {
			t.Fatal("showed the error screen before the last retry returned")
		}

		view.finishGameRead(nil, readErr)
		if !view.gameReadFailed || view.gameKnown {
			t.Fatal("the last failure did not show the lookup error")
		}
	})
}
