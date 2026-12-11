package fixer4001

import (
	"strings"

	"golang.org/x/mod/semver"
)

type BuildRequirements struct {
	Toolset           string
	MinimumMSBuild    string
	MinimumMSVC       string
	WindowsSDKVersion string
}

func RequirementsForRelease(provider, tag string) BuildRequirements {
	tag = strings.TrimSpace(tag)
	if tag == "" || semver.Canonical(tag) != tag {
		return BuildRequirements{}
	}

	v143 := BuildRequirements{Toolset: "v143", MinimumMSBuild: "17.0", MinimumMSVC: "14.30"}
	provider = strings.ToLower(strings.TrimSpace(provider))
	switch provider {
	case "spectrumqt":
		if semver.Compare(tag, "v0.1.0") >= 0 && semver.Compare(tag, "v1.4.6") <= 0 {
			return v143
		}
	case "myparsleycat":
		switch {
		case semver.Compare(tag, "v1.2.2-nhd.10") >= 0 && semver.Compare(tag, "v1.3.3-nhd.33") <= 0:
			return v143
		case semver.Compare(tag, "v1.3.4-nhd.34") >= 0 && semver.Compare(tag, "v3.0.1") <= 0:
			return BuildRequirements{
				Toolset:           "v145",
				MinimumMSBuild:    "18.12",
				MinimumMSVC:       "14.52",
				WindowsSDKVersion: "10.0.26100.0",
			}
		}
	}
	return BuildRequirements{}
}
