package gamelink

const AnalysisDirectory uint32 = 1 << 27

const (
	HuntQuery uint8 = iota
	HuntBegin
	HuntEnable
	HuntDisable
	HuntNext
	HuntPrevious
	HuntSelect
	HuntMark
	HuntMode
	HuntEnd
	HuntClear
)

const (
	AnalysisQuery uint8 = iota
	AnalysisBegin
	AnalysisCancel
)

const (
	AnalysisIdle uint8 = iota
	AnalysisRecording
	AnalysisSaving
	AnalysisComplete
	AnalysisPartial
	AnalysisFailed
	AnalysisCancelled
	AnalysisExternal
)

type HuntTarget struct {
	Kind  uint8
	Value uint64
}

func encodeHuntTargets(e *encoder, items []HuntTarget) {
	e.count16(len(items))
	for _, t := range items {
		e.u8(t.Kind)
		e.u64(t.Value)
	}
}

func decodeHuntTargets(d *decoder) []HuntTarget {
	items := make([]HuntTarget, d.count16(9))
	for i := range items {
		items[i] = HuntTarget{Kind: d.u8(), Value: d.u64()}
	}
	return items
}

type Hunt struct {
	Action uint8
	Kind   uint8
	Mode   uint8
	ID     uint64
	Target uint64
	Offset uint32
	Limit  uint16
}

func (Hunt) Type() MessageType { return TypeHunt }

func (m Hunt) encode(e *encoder) {
	e.u8(m.Action)
	e.u8(m.Kind)
	e.u8(m.Mode)
	e.u64(m.ID)
	e.u64(m.Target)
	e.u32(m.Offset)
	e.u16(m.Limit)
}

type HuntState struct {
	Frame     uint64
	Enabled   bool
	Busy      bool
	Mode      uint8
	Supported uint16
	Total     uint32
	Selected  []HuntTarget
	Visited   []HuntTarget
	Related   []HuntTarget
	Truncated bool
}

func (HuntState) Type() MessageType { return TypeHuntState }

func (m HuntState) encode(e *encoder) {
	e.u64(m.Frame)
	e.bool(m.Enabled)
	e.bool(m.Busy)
	e.u8(m.Mode)
	e.u16(m.Supported)
	e.u32(m.Total)
	encodeHuntTargets(e, m.Selected)
	encodeHuntTargets(e, m.Visited)
	encodeHuntTargets(e, m.Related)
	e.bool(m.Truncated)
}

type Analyse struct {
	Action       uint8
	ID           uint64
	Frames       uint16
	Options      uint32
	FirstDraw    uint32
	LastDraw     uint32
	Shader       uint64
	MaxResources uint16
	ReadbackMB   uint16
}

func (Analyse) Type() MessageType { return TypeAnalyse }

func (m Analyse) encode(e *encoder) {
	e.u8(m.Action)
	e.u64(m.ID)
	e.u16(m.Frames)
	e.u32(m.Options)
	e.u32(m.FirstDraw)
	e.u32(m.LastDraw)
	e.u64(m.Shader)
	e.u16(m.MaxResources)
	e.u16(m.ReadbackMB)
}

type AnalysisState struct {
	Frame         uint64
	Ready         bool
	Phase         uint8
	Options       uint32
	Requested     uint16
	Recorded      uint16
	Draws         uint32
	Matched       uint32
	Resources     uint32
	Missing       uint32
	ReservedBytes uint64
	Directory     string
	Detail        string
}

func (AnalysisState) Type() MessageType { return TypeAnalysisState }

func (m AnalysisState) encode(e *encoder) {
	e.u64(m.Frame)
	e.bool(m.Ready)
	e.u8(m.Phase)
	e.u32(m.Options)
	e.u16(m.Requested)
	e.u16(m.Recorded)
	e.u32(m.Draws)
	e.u32(m.Matched)
	e.u32(m.Resources)
	e.u32(m.Missing)
	e.u64(m.ReservedBytes)
	e.str(m.Directory)
	e.str(m.Detail)
}
