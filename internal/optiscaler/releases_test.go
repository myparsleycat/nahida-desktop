package optiscaler

import (
	"strings"
	"testing"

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
