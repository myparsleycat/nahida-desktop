package optiscaler

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"

	"nahida.live/desktop/internal/github"
)

func TestNightlyReleases(t *testing.T) {
	t.Parallel()
	var releases []github.Release
	for _, date := range []string{"20261121", "20261122", "20261227", "20261301", "20261228"} {
		releases = append(releases, github.Release{TagName: "nightly-" + date, Prerelease: true, Assets: []github.Asset{
			{
				Name:   "OptiScaler_v10.0.1-pre1_" + date + "_7e008081.7z",
				Size:   73023793,
				Digest: "sha256:" + strings.Repeat("b", 64),
			},
		}})
	}
	releases[4].Assets[0].Name = releases[2].Assets[0].Name
	builds, err := Nightly.releases(releases)
	if err != nil || len(builds) != 2 || builds[0].version != "nightly-20261227" ||
		builds[1].version != "nightly-20261122" {
		t.Fatalf("eligible builds = %+v, %v", builds, err)
	}
	if _, err := Stable.releases(releases); err == nil {
		t.Fatal("nightlies appeared in stable releases")
	}
}

func TestSharedDownloadCancellation(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		var o OptiScaler
		first, cancelFirst := context.WithCancel(t.Context())
		defer cancelFirst()
		second, cancelSecond := context.WithCancel(t.Context())
		defer cancelSecond()
		finish := make(chan struct{})
		started := make(chan struct{}, 3)
		run := func(ctx context.Context) error {
			started <- struct{}{}
			select {
			case <-finish:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		wait := func(ctx context.Context) <-chan error {
			done := make(chan error, 1)
			go func() { done <- o.sharedDownload(ctx, "package", run) }()
			synctest.Wait()
			return done
		}

		leader := wait(first)
		other := wait(second)
		live := wait(t.Context())
		cancelSecond()
		synctest.Wait()
		select {
		case err := <-other:
			if !errors.Is(err, context.Canceled) {
				t.Errorf("waiter cancellation: %v", err)
			}
		default:
			t.Error("canceled caller still waiting")
		}

		cancelFirst()
		synctest.Wait()
		close(finish)
		if err := <-leader; !errors.Is(err, context.Canceled) {
			t.Errorf("first caller: %v", err)
		}
		if err := <-live; err != nil {
			t.Errorf("unrelated caller: %v", err)
		}
		if len(started) != 1 {
			t.Errorf("started %d downloads", len(started))
		}
	})
}
