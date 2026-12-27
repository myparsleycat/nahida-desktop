package optiscaler

import (
	"encoding/hex"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/mod/semver"

	"nahida.live/desktop/internal/github"
)

type Channel string

const (
	Stable  Channel = "stable"
	Nightly Channel = "nightly"
)

type Selection struct {
	Channel Channel `json:"channel"`
	Pinned  string  `json:"pinned,omitempty"`
}

func (s Selection) Valid() bool {
	return (s.Channel == Stable || s.Channel == Nightly) && (s.Pinned == "" || s.Channel.supports(s.Pinned))
}

func (c Channel) repo() github.Repo {
	name := "OptiScaler"
	if c == Nightly {
		name = "OptiScaler-nightly"
	}
	return github.Repo{Owner: "optiscaler", Name: name}
}

func (c Channel) supports(version string) bool {
	if c == Nightly {
		date, ok := strings.CutPrefix(version, "nightly-")
		_, err := time.Parse("20060102", date)
		return ok && err == nil && date >= "20261122"
	}
	// The external library layout relies on the 0.9.3+ OptiDllPath handling.
	v := "v" + version
	return c == Stable && semver.IsValid(v) && semver.Canonical(v) == v && semver.Prerelease(v) == "" &&
		semver.MajorMinor(v) == "v0.9" && semver.Compare(v, "v0.9.3") >= 0
}

func (c Channel) newer(a, b string) int {
	if c == Nightly {
		return strings.Compare(b, a)
	}
	return semver.Compare("v"+b, "v"+a)
}

type release struct {
	channel                           Channel
	version, tag, name, digest, build string
	size                              int64
}

func (c Channel) releases(list []github.Release) ([]release, error) {
	var out []release
	for _, item := range list {
		version := item.TagName
		if c == Stable {
			var ok bool
			version, ok = strings.CutPrefix(version, "v")
			if !ok || item.Prerelease {
				continue
			}
		}
		if item.Draft || !c.supports(version) {
			continue
		}
		for _, asset := range item.Assets {
			name := strings.ToLower(asset.Name)
			digest, found := strings.CutPrefix(asset.Digest, "sha256:")
			if !strings.HasSuffix(name, ".7z") || filepath.Base(name) != name || !found || len(digest) != 64 ||
				asset.Size <= 0 ||
				asset.Size > 256<<20 {
				continue
			}
			if _, err := hex.DecodeString(digest); err != nil {
				continue
			}
			build := ""
			if c == Nightly {
				parts := strings.Split(strings.TrimSuffix(name, ".7z"), "_")
				if len(parts) != 4 || parts[0] != "optiscaler" || !semver.IsValid(parts[1]) ||
					semver.Major(parts[1]) != "v10" ||
					parts[2] != strings.TrimPrefix(version, "nightly-") ||
					len(parts[3]) != 8 {
					continue
				}
				if _, err := hex.DecodeString(parts[3]); err != nil {
					continue
				}
				build = strings.TrimPrefix(parts[1], "v") + " · " + parts[3]
			} else if !strings.HasPrefix(name, "optiscaler_"+version+"-") {
				continue
			}
			out = append(
				out,
				release{
					channel: c,
					version: version,
					tag:     item.TagName,
					name:    asset.Name,
					build:   build,
					digest:  strings.ToLower(digest),
					size:    asset.Size,
				},
			)
			break
		}
	}
	if len(out) == 0 {
		return nil, errors.New("no supported OptiScaler release")
	}
	slices.SortFunc(out, func(a, b release) int { return c.newer(a.version, b.version) })
	return out, nil
}
