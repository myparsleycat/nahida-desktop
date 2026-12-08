package app

import (
	"errors"

	"github.com/myparsleycat/fairy/keyboard"
	"github.com/myparsleycat/fairy/shortcut"

	"nahida.live/desktop/internal/infra"
)

// changeShortcut checks a shortcut recorded in the settings. While the overlay's game has the foreground it
// registers the new chord before releasing the old one; otherwise it only checks that no other program holds it.
func (o *gameOverlay) changeShortcut(chord keyboard.Chord) error {
	if chord.Key == 0 {
		o.unregisterShortcut()
		o.hotkeyGen.Add(1)
		o.hotkey = ""
		return nil
	}
	// RegisterHotKey refuses a chord this process already holds, as it would one held by another program.
	if chord.String() == o.shortcutSet {
		o.hotkeyGen.Add(1)
		o.hotkey, o.shortcutFailed = chord.String(), ""
		return nil
	}
	id, err := shortcut.Register(chord, o.togglePanel)
	if err != nil {
		return err
	}
	o.hotkeyGen.Add(1)
	o.hotkey, o.shortcutFailed = chord.String(), ""
	if !o.shortcutWanted() {
		shortcut.Unregister(id)
		return nil
	}
	o.unregisterShortcut()
	o.shortcutID, o.shortcutSet = id, chord.String()
	return nil
}

func (o *gameOverlay) shortcutWanted() bool {
	s := o.session
	return o.modManager && s != nil && (!o.foregroundKnown || o.foregroundPID == s.id.PID)
}

func (o *gameOverlay) syncShortcut() {
	if o.shortcutWanted() {
		o.registerShortcut()
	} else {
		o.unregisterShortcut()
	}
}

// registerShortcut registers the stored chord for the overlay's game unless it is already registered or
// another program held it on the last attempt.
func (o *gameOverlay) registerShortcut() {
	chord, err := keyboard.ParseChord(o.hotkey)
	if err != nil {
		// A cleared shortcut is stored empty.
		o.unregisterShortcut()
		return
	}
	if chord.String() == o.shortcutSet || chord.String() == o.shortcutFailed {
		return
	}
	o.unregisterShortcut()
	id, err := shortcut.Register(chord, o.togglePanel)
	if errors.Is(err, shortcut.ErrTaken) {
		o.shortcutFailed = chord.String()
		o.opts.Shell.GameOverlayShortcutTaken(chord.String())
		return
	}
	if err != nil {
		_ = infra.ReportError(o.opts.Log, err, "GameOverlay", infra.Diagnostic{
			Operation: "register-shortcut", Fields: map[string]any{"chord": chord.String()},
		})
		return
	}
	o.shortcutID, o.shortcutSet = id, chord.String()
}

func (o *gameOverlay) unregisterShortcut() {
	if o.shortcutSet == "" {
		return
	}
	shortcut.Unregister(o.shortcutID)
	o.shortcutID, o.shortcutSet = 0, ""
}
