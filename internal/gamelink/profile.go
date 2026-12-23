package gamelink

const (
	ProfileQuery uint8 = iota
	ProfileBegin
	ProfileStop
	ProfileCancel
)
const (
	ProfileIdle uint8 = iota
	ProfileWarmup
	ProfileRecording
	ProfileDraining
	ProfileComplete
	ProfileCancelled
	ProfileExpired
)
const (
	ProfileThreadCPU uint8 = 1 << iota
	ProfileDetail
)

type Profile struct {
	Action     uint8
	ID         uint64
	Frames     uint16
	Warmup     uint16
	DurationMS uint32
	Flags      uint8
	Offset     uint16
	Limit      uint16
}

func (Profile) Type() MessageType { return TypeProfile }

func (m Profile) encode(e *encoder) {
	e.u8(m.Action)
	e.u64(m.ID)
	e.u16(m.Frames)
	e.u16(m.Warmup)
	e.u32(m.DurationMS)
	e.u8(m.Flags)
	e.u16(m.Offset)
	e.u16(m.Limit)
}

type ProfileFrame struct {
	Frame        uint64
	IntervalNS   uint64
	Draws        uint32
	MainCategory uint16
	MainNS       uint64
}

func (m ProfileFrame) encode(e *encoder) {
	e.u64(m.Frame)
	e.u64(m.IntervalNS)
	e.u32(m.Draws)
	e.u16(m.MainCategory)
	e.u64(m.MainNS)
}

type ProfileMetric struct {
	Kind     uint8
	Category uint16
	Name     string
	Calls    uint64
	TotalNS  uint64
	Bytes    uint64
}

func (m ProfileMetric) encode(e *encoder) {
	e.u8(m.Kind)
	e.u16(m.Category)
	e.str(m.Name)
	e.u64(m.Calls)
	e.u64(m.TotalNS)
	e.u64(m.Bytes)
}

type ProfileState struct {
	Phase         uint8
	Flags         uint8
	Warmed        uint16
	Recorded      uint16
	CPUNS         uint64
	CPUValid      bool
	Truncated     bool
	IncompleteGPU uint32
	Offset        uint16
	Samples       []ProfileFrame
	Metrics       []ProfileMetric
}

func (ProfileState) Type() MessageType { return TypeProfileState }

func (m ProfileState) encode(e *encoder) {
	e.u8(m.Phase)
	e.u8(m.Flags)
	e.u16(m.Warmed)
	e.u16(m.Recorded)
	e.u64(m.CPUNS)
	e.bool(m.CPUValid)
	e.bool(m.Truncated)
	e.u32(m.IncompleteGPU)
	e.u16(m.Offset)
	e.count16(len(m.Samples))
	for _, value := range m.Samples {
		value.encode(e)
	}
	e.count16(len(m.Metrics))
	for _, value := range m.Metrics {
		value.encode(e)
	}
}
