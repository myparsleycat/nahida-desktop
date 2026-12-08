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

func TestOverlayToggleLockBlocked(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		panel     bool
		notices   bool
		wantHUD   bool
		wantFrame int
	}{
		{
			name:      "panel closed with notices enabled",
			panel:     false,
			notices:   true,
			wantHUD:   true,
			wantFrame: 1,
		},
		{
			name:      "panel closed with notices disabled",
			panel:     false,
			notices:   false,
			wantHUD:   false,
			wantFrame: 0,
		},
		{
			name:      "panel open ignores in-game blocked event",
			panel:     true,
			notices:   true,
			wantHUD:   false,
			wantFrame: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			frames := 0
			view := &GameOverlay{
				shell:   &Shell{},
				panel:   tt.panel,
				notices: tt.notices,
				opts:    GameOverlayOptions{RequestFrame: func() { frames++ }},
			}
			view.ToggleLockBlocked()
			if got := view.HasHUD(); got != tt.wantHUD {
				t.Fatalf("HasHUD() = %v, want %v", got, tt.wantHUD)
			}
			if frames != tt.wantFrame {
				t.Fatalf("RequestFrame calls = %d, want %d", frames, tt.wantFrame)
			}
		})
	}
}
