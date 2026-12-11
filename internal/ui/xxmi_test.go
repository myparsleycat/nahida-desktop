package ui

import (
	"context"
	"strings"
	"testing"
	"time"

	"nahida.live/desktop/internal/xxmi"
)

// CheckUpdates emits the event that sets the updates query; a value set that way must count as fresh, or every
// frame starts another check.
func TestFetchFreshKeepsValueSetByEvent(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	shell := &Shell{App: &App{deps: Deps{Ready: func(context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}}}}
	var q query[int]
	q.set(1)
	fetchFresh(shell, &q, time.Hour, func(context.Context) (int, error) { return 2, nil })
	if q.loading {
		t.Error("a value set by an event was read again at once")
	}
}

func TestLibraryUpdateUsesMostRecentDeployment(t *testing.T) {
	t.Parallel()

	earlier := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	later := earlier.Add(time.Hour)
	updates := []xxmi.UpdateStatus{
		{
			Importer: "APMI", Package: "xxmi-libs-myparsleycat", LibsProvider: "myparsleycat",
			Available: true, DeployedVersion: "1.3.4-nhd.44", DeployedAt: earlier, LatestVersion: "2.0.2",
		},
		{
			Importer: "EFMI", Package: "xxmi-libs", LibsProvider: "spectrumqt",
			Available: true, DeployedVersion: "1.4.4", DeployedAt: later, LatestVersion: "1.4.5",
		},
		{
			Importer: "GIMI", Package: "xxmi-libs-myparsleycat", LibsProvider: "myparsleycat",
			Available: true, Installed: "2.0.1", LatestVersion: "2.0.2",
		},
		{
			Importer: "WWMI", Package: "xxmi-libs-myparsleycat", LibsProvider: "myparsleycat",
			Available: true, DeployedVersion: "2.0.1", DeployedAt: later, LatestVersion: "2.0.2",
		},
	}
	pending := installableUpdates(updates)
	if len(pending) != 2 {
		t.Fatalf("pending updates = %+v", pending)
	}
	if got := updateLine(pending[0]); !strings.HasSuffix(got, "2.0.1 → 2.0.2") {
		t.Errorf("myparsleycat dashboard line = %q", got)
	}
	if got := updateLine(pending[1]); !strings.HasSuffix(got, "1.4.4 → 1.4.5") {
		t.Errorf("SpectrumQT dashboard line = %q", got)
	}
	if got := updateLine(updates[0]); !strings.HasSuffix(got, "1.3.4-nhd.44 → 2.0.2") {
		t.Errorf("APMI update line = %q", got)
	}
	if got := updateLine(updates[2]); !strings.HasSuffix(got, "myparsleycat): 2.0.2") {
		t.Errorf("GIMI update line without a deployment = %q", got)
	}
}

func TestLibraryUpdateSeparatesDeployedVersionFromPin(t *testing.T) {
	t.Parallel()
	const prefix = "page.setting.xxmi.builtin."
	entry := xxmi.UpdateStatus{
		LibsProvider: "spectrumqt", Package: "xxmi-libs", Installed: "1.4.5", UpdatesPin: true,
		DeployedVersion: "1.4.3", LatestVersion: "1.4.4", Available: true, Downgrade: true,
	}
	deployed := T(prefix+"updateDeployedVersion", "version", "1.4.3")
	pin := T(prefix+"updatePinnedVersion", "version", "1.4.5")
	downgrade := T(prefix + "downgrade")
	if want := deployed + ": " + pin + " → 1.4.4 (" + downgrade + ")"; !strings.HasSuffix(updateLine(entry), want) {
		t.Errorf("pin update = %q, want suffix %q", updateLine(entry), want)
	}
	entry.UpdatesPin = false
	if line := updateLine(entry); !strings.HasSuffix(line, "1.4.3 → 1.4.4") || entry.DisplayDowngrade() {
		t.Errorf("update from deployed version = %q", line)
	}
}
