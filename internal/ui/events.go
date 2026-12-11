package ui

import (
	"slices"
	"sync"
	"sync/atomic"

	"github.com/myparsleycat/fairy"
)

// Events carries backend events to the UI. Backend packages emit through Emit, which may be called from any
// goroutine, also before the message loop starts; handlers registered with On run on the UI thread.
type Events struct {
	mu       sync.RWMutex
	handlers map[string][]*eventHandler
}

type eventHandler struct {
	run     func([]any)
	removed atomic.Bool
}

func NewEvents() *Events { return &Events{handlers: map[string][]*eventHandler{}} }

// Emit queues the event for its handlers. An event nobody handles is dropped here, so frequent progress
// events do not rebuild the windows.
func (e *Events) Emit(name string, data ...any) {
	if dispatch := e.dispatch(name, data); dispatch != nil {
		fairy.Go(dispatch)
	}
}

func (e *Events) dispatch(name string, data []any) func() {
	e.mu.RLock()
	handlers := e.handlers[name]
	e.mu.RUnlock()
	if len(handlers) == 0 {
		return nil
	}
	return func() {
		for _, handler := range handlers {
			if !handler.removed.Load() {
				handler.run(data)
			}
		}
	}
}

func (e *Events) On(name string, run func(data []any)) func() {
	handler := &eventHandler{run: run}
	e.mu.Lock()
	e.handlers[name] = slices.Concat(e.handlers[name], []*eventHandler{handler})
	e.mu.Unlock()
	return func() {
		handler.removed.Store(true)
		e.mu.Lock()
		handlers := slices.DeleteFunc(
			slices.Clone(e.handlers[name]),
			func(other *eventHandler) bool { return other == handler },
		)
		if len(handlers) == 0 {
			delete(e.handlers, name)
		} else {
			e.handlers[name] = handlers
		}
		e.mu.Unlock()
	}
}
