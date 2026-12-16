package togglepersist

import (
	"sync"

	"golang.org/x/sync/semaphore"

	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/xxmi"
)

type Options struct {
	Log       *infra.Log
	EventEmit func(string, ...any)
	Settings  any
	XXMI      *xxmi.XXMI
	// Link reaches the running games; nil leaves toggle changes to the INI files.
	Link Link
}

type Service struct {
	log       *infra.Log
	emit      func(string, ...any)
	settings  any
	xxmi      *xxmi.XXMI
	link      Link
	persistMu *semaphore.Weighted
	watchMu   *semaphore.Weighted
	persist   *persistEngine

	previewMu        sync.Mutex
	previews         map[*GamePreview]struct{}
	previewsClosed   bool
	liveReadFailures infra.DiagnosticThrottle
}

func New() *Service { return NewWithOptions(Options{}) }

func NewWithOptions(opts Options) *Service {
	t := &Service{
		log:       opts.Log,
		emit:      opts.EventEmit,
		settings:  opts.Settings,
		xxmi:      opts.XXMI,
		link:      opts.Link,
		persist:   newPersistEngine(),
		persistMu: semaphore.NewWeighted(1),
		watchMu:   semaphore.NewWeighted(1),
		previews:  make(map[*GamePreview]struct{}),
	}
	t.persist.emit = func(logs []string) { t.emitEvent("setting:xxmi:persistLogs", logs) }
	t.persist.infoFn = func(message string) {
		t.log.Info(message, "TogglePersist")
	}
	var persistDiagnostics infra.DiagnosticThrottle
	t.persist.diagnosticFn = func(err error, message string) {
		persistDiagnostics.Report(
			t.log,
			err,
			"TogglePersist",
			infra.Diagnostic{
				Operation: "toggle-persist",
				Stage:     "background",
				Fields:    map[string]any{"context": message},
			},
		)
	}
	t.persist.errorFn = func(message string) {
		t.log.Error(message, "TogglePersist")
	}
	return t
}

func (t *Service) emitEvent(name string, data any) {
	if t.emit != nil {
		t.emit(name, data)
	}
}

func (t *Service) Shutdown() error {
	return t.shutdownPersistWatcher()
}
