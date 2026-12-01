package frameswap

const (
	ReasonClockUnsupported       = "CLOCK_UNSUPPORTED"
	ReasonClockRangeMutable      = "CLOCK_RANGE_MUTABLE"
	ReasonClockWrittenElsewhere  = "CLOCK_WRITTEN_ELSEWHERE"
	ReasonTooFewFrames           = "TOO_FEW_FRAMES"
	ReasonSelectionNotUniform    = "SELECTION_NOT_UNIFORM"
	ReasonSelectionRangeMismatch = "SELECTION_RANGE_MISMATCH"
	ReasonResourceMissing        = "RESOURCE_MISSING"
	ReasonUnbalancedSection      = "UNBALANCED_SECTION"
)

type Rejection struct {
	Part   string
	Reason string
	Detail string
}
