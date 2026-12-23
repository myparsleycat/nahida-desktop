package gamecontrol

import (
	"math"
	"testing"

	"nahida.live/desktop/internal/gamelink"
)

func TestFrameDistribution(t *testing.T) {
	report := ProfileReport{Settings: ProfileRequest{Threshold: 95, Detail: true}}
	state := gamelink.ProfileState{CPUValid: true, CPUNS: 172000000}
	for i := uint64(100); i > 0; i-- {
		state.Samples = append(state.Samples, gamelink.ProfileFrame{Frame: 1000 + i, IntervalNS: i * 1e6})
	}
	if err := report.summarize(state); err != nil {
		t.Fatal(err)
	}
	s := report.Statistics
	if s.Mean != 50.5 || s.Median != 50.5 ||
		s.P90 != 90 || s.P95 != 95 || s.P99 != 99 ||
		s.Low != 10 || s.Spikes != 5 ||
		s.Worst.Frame != "1100" ||
		*s.ThreadCPU != 1.72 ||
		math.Abs(s.StdDev-math.Sqrt(9999.0/12)) > 1e-9 ||
		report.Frames[0].Frame != "1100" {
		t.Fatalf("incorrect timing distribution or lost frame order: %+v", s)
	}
	state.Samples = append(state.Samples, gamelink.ProfileFrame{IntervalNS: 101000000})
	report = ProfileReport{}
	if err := report.summarize(state); err != nil {
		t.Fatal(err)
	}
	if report.Statistics.Low != 1000.0/100.5 || report.Statistics.P99 != 100 {
		t.Fatalf("incorrect tail rounding: %+v", report.Statistics)
	}
}
