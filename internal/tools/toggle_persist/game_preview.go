package togglepersist

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"nahida.live/desktop/internal/gamelink"
	"nahida.live/desktop/internal/infra"
)

const (
	// gamePreviewRestoreDelay is how long the games keep a preview after it ends, for the next one to replace it.
	gamePreviewRestoreDelay = 150 * time.Millisecond
)

// gamePreviewRetryDelays space the attempts to send a state again to a game that answered BUSY or is
// reconnecting, which the link manager does at once after a dropped pipe.
var gamePreviewRetryDelays = []time.Duration{
	200 * time.Millisecond, 400 * time.Millisecond, 800 * time.Millisecond, 1600 * time.Millisecond,
	3200 * time.Millisecond,
}

// GamePreviewINI is the toggle state one INI previews, keyed by the declared names without `$`.
type GamePreviewINI struct {
	Path  string
	State map[string]any
}

// GamePreview shows the toggle values the model viewer previews in the running games that load the mod, and
// sets back the values the games had once the preview ends. One goroutine sends the requests in order and only
// the latest state, so hovering down a list does not queue requests in the game.
type GamePreview struct {
	service      *Service
	wake         chan struct{}
	done         chan struct{}
	cancel       context.CancelFunc
	restoreDelay time.Duration
	failures     infra.DiagnosticThrottle

	mu      sync.Mutex
	pending []GamePreviewINI
	closed  bool

	// The fields below belong to the run goroutine. contents caches the INIs read while a preview lasts.
	contents map[string]string
	games    map[uint32]*previewGame
}

// previewGame holds, by variable name, the values a game had before the preview and the values it has now.
// missing lists the names the game does not declare.
type previewGame struct {
	original map[string]float32
	shown    map[string]float32
	missing  map[string]bool
}

// NewGamePreview starts the preview of one model viewer. Close it when the viewer closes.
func (t *Service) NewGamePreview() *GamePreview {
	t.previewMu.Lock()
	defer t.previewMu.Unlock()
	if t.previewsClosed {
		return &GamePreview{closed: true}
	}
	ctx, cancel := context.WithCancel(context.Background())
	p := &GamePreview{
		service: t, wake: make(chan struct{}, 1), restoreDelay: gamePreviewRestoreDelay,
		done: make(chan struct{}), cancel: cancel, games: map[uint32]*previewGame{},
	}
	t.previews[p] = struct{}{}
	go func() {
		defer cancel()
		p.run(ctx)
		t.previewMu.Lock()
		delete(t.previews, p)
		close(p.done)
		t.previewMu.Unlock()
	}()
	return p
}

func (t *Service) CloseGamePreviews(ctx context.Context) error {
	t.previewMu.Lock()
	t.previewsClosed = true
	previews := slices.Collect(maps.Keys(t.previews))
	t.previewMu.Unlock()
	for _, p := range previews {
		p.Close()
	}
	for _, p := range previews {
		select {
		case <-p.done:
		case <-ctx.Done():
			for _, p := range previews {
				p.cancel()
			}
			return ctx.Err()
		}
	}
	return nil
}

// Show previews inis in the games; nil ends the preview and sets back the values it changed.
func (p *GamePreview) Show(inis []GamePreviewINI) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	p.pending = inis
	p.signal()
}

// Close ends the preview without waiting for the games to get their values back.
func (p *GamePreview) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	p.closed, p.pending = true, nil
	p.signal()
}

func (p *GamePreview) signal() {
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

func (p *GamePreview) run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-p.wake:
		}
		inis, closed := p.next(ctx)
		failed := p.show(ctx, inis)
		for _, delay := range gamePreviewRetryDelays {
			if len(failed) == 0 {
				break
			}
			wake := (<-chan struct{})(p.wake)
			if closed {
				wake = nil
			}
			if !waitGamePreview(ctx, delay, wake) {
				// A new state replaces the failed one; leave it for the loop to take.
				p.signal()
				failed = nil
				break
			}
			inis, closed = p.take()
			failed = p.show(ctx, inis)
		}
		if ctx.Err() != nil {
			return
		}

		// The values a game refused to take back stay in it; forgetting them keeps a later preview from setting
		// the game back to values from before it, such as ones applied to the game since.
		for _, pid := range failed {
			delete(p.games, pid)
			p.service.log.Warn(
				fmt.Sprintf("Game %d keeps the toggle values the model viewer previewed", pid),
				"TogglePersist.gamePreview",
			)
		}
		if closed {
			return
		}
	}
}

func (p *GamePreview) take() ([]GamePreviewINI, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.pending, p.closed
}

// next takes the state to show. The end of a preview is held back for restoreDelay: moving the pointer to the
// next row of a list leaves the previous row first, and setting the values back in between would show them in
// the game for a frame.
func (p *GamePreview) next(ctx context.Context) ([]GamePreviewINI, bool) {
	inis, closed := p.take()
	if len(inis) > 0 || closed || len(p.games) == 0 {
		return inis, closed
	}
	deadline := time.Now().Add(p.restoreDelay)
	for !waitGamePreview(ctx, time.Until(deadline), p.wake) {
		if inis, closed := p.take(); len(inis) > 0 || closed || ctx.Err() != nil {
			return inis, closed
		}
	}
	return p.take()
}

func waitGamePreview(ctx context.Context, d time.Duration, wake <-chan struct{}) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-wake:
		return false
	case <-ctx.Done():
		return false
	}
}

// show returns games that can retry, including those that have yet to confirm a restore.
func (p *GamePreview) show(ctx context.Context, inis []GamePreviewINI) []uint32 {
	desired := map[uint32]map[string]float32{}
	for _, ini := range inis {
		links, _ := p.service.gameLinks(ini.Path, gamelink.SessionID{})
		if len(links) == 0 {
			continue
		}
		content, err := p.content(ini.Path)
		if err != nil {
			p.failures.Report(p.service.log, err, "TogglePersist.gamePreview", infra.Diagnostic{
				Operation: "game-preview", Stage: "read-ini",
				ThrottleSubject: ini.Path,
				Fields:          map[string]any{"path": ini.Path},
			})
			continue
		}
		for _, link := range links {
			for _, assign := range gameAssignments(content, link.namespace, ini.State, false) {
				if desired[link.pid] == nil {
					desired[link.pid] = map[string]float32{}
				}
				desired[link.pid][assign.Name] = assign.Value
			}
		}
	}

	for pid := range p.games {
		if desired[pid] == nil {
			desired[pid] = map[string]float32{}
		}
	}
	var failed []uint32
	for pid, values := range desired {
		if _, closed := p.take(); ctx.Err() != nil || closed && len(inis) > 0 {
			return failed
		}
		err := p.showGame(ctx, pid, values)
		switch {
		case err == nil:
			continue
		case !p.running(pid):
			delete(p.games, pid)
			continue
		case len(values) == 0 || !errors.Is(err, context.DeadlineExceeded):
			failed = append(failed, pid)
		}
		p.failures.Report(p.service.log, err, "TogglePersist.gamePreview", infra.Diagnostic{
			Operation: "game-preview", Fields: map[string]any{"pid": pid, "variables": len(values)},
		})
	}
	if len(p.games) == 0 {
		p.contents = nil
	}
	return failed
}

// running reports whether the game is still running, though its link may be reconnecting.
func (p *GamePreview) running(pid uint32) bool {
	return slices.ContainsFunc(p.service.link.States(), func(state gamelink.State) bool {
		return state.PID == pid
	})
}

func (p *GamePreview) content(path string) (string, error) {
	if content, ok := p.contents[path]; ok {
		return content, nil
	}
	content, _, err := readPersistINI(path)
	if err != nil {
		return "", err
	}
	if p.contents == nil {
		p.contents = map[string]string{}
	}
	p.contents[path] = string(content)
	return string(content), nil
}

// showGame sets the variables of one game to values, and the variables an earlier state previewed but values
// leaves out back to what the game had.
func (p *GamePreview) showGame(ctx context.Context, pid uint32, values map[string]float32) error {
	game := p.games[pid]
	if game == nil {
		if len(values) == 0 {
			return nil
		}
		game = &previewGame{original: map[string]float32{}, shown: map[string]float32{}, missing: map[string]bool{}}
		p.games[pid] = game
	}

	var unread []string
	for name := range values {
		if _, ok := game.original[name]; !ok && !game.missing[name] {
			unread = append(unread, name)
		}
	}
	if len(unread) > 0 {
		slices.Sort(unread)
		reply, err := p.request(ctx, pid, gamelink.GetVars{Names: unread})
		if err != nil {
			return fmt.Errorf("read game variables: %w", err)
		}
		read, ok := reply.(gamelink.VarsReply)
		if !ok {
			return fmt.Errorf("read game variables: unexpected reply %T", reply)
		}
		for _, value := range read.Values {
			if value.Exists {
				game.original[value.Name], game.shown[value.Name] = value.Value, value.Value
			} else {
				game.missing[value.Name] = true
			}
		}
	}

	var vars []gamelink.Assign
	for _, name := range slices.Sorted(maps.Keys(game.original)) {
		want, ok := values[name]
		if !ok {
			want = game.original[name]
		}
		if shown, confirmed := game.shown[name]; !confirmed || shown != want {
			vars = append(vars, gamelink.Assign{Name: name, Value: want})
		}
	}
	if len(vars) > 0 {
		if err := p.setVars(ctx, pid, game, vars, len(values) == 0); err != nil {
			return err
		}
	}

	if len(values) == 0 {
		delete(p.games, pid)
	}
	return nil
}

func (p *GamePreview) setVars(
	ctx context.Context, pid uint32, game *previewGame, vars []gamelink.Assign, restoring bool,
) error {
	reply, err := p.request(ctx, pid, gamelink.SetVars{Vars: vars})
	if errors.Is(err, context.DeadlineExceeded) {
		// The game may apply a queued write after the deadline. Keep those values unconfirmed for restoration.
		for _, v := range vars {
			delete(game.shown, v.Name)
		}
		if !restoring {
			return nil
		}
	}
	if err != nil {
		return fmt.Errorf("set game variables: %w", err)
	}
	applied, ok := reply.(gamelink.VarsApplied)
	if !ok {
		return fmt.Errorf("set game variables: unexpected reply %T", reply)
	}
	for _, value := range applied.Values {
		if value.Exists {
			game.shown[value.Name] = value.Value
			if restoring && value.Value != game.original[value.Name] && err == nil {
				err = fmt.Errorf("game kept %s at %v during restore", value.Name, value.Value)
			}
		}
	}
	return err
}

func (p *GamePreview) request(ctx context.Context, pid uint32, msg gamelink.Message) (gamelink.Message, error) {
	ctx, cancel := context.WithTimeout(ctx, gameApplyTimeout)
	defer cancel()
	return p.service.link.Request(ctx, pid, msg)
}
