package gamelink

const (
	DiagnosticsQuery uint8 = iota
	DiagnosticsBegin
	DiagnosticsEnd
	DiagnosticsCancel
)

const (
	DiagnosticsFailures uint8 = iota + 1
	DiagnosticsDependencies
	DiagnosticsLOD
)

const (
	MaxRenderFailures     = 256
	MaxRenderDependencies = 4096
)

type RenderDiagnostics struct {
	Action     uint8
	ID         uint64
	Mode       uint8
	DurationMS uint32
	After      uint64
	Limit      uint16
	Queues     bool
}

func (RenderDiagnostics) Type() MessageType { return TypeRenderDiagnostics }

func (m RenderDiagnostics) encode(e *encoder) {
	e.u8(m.Action)
	e.u64(m.ID)
	e.u8(m.Mode)
	e.u32(m.DurationMS)
	e.u64(m.After)
	e.u16(m.Limit)
	e.bool(m.Queues)
}

type RenderReason struct {
	Stage, Reason string
	Count         uint16
}

type RenderEvent struct {
	Sequence, Frame                      uint64
	ElapsedMS                            uint32
	Stage, Reason                        string
	List, Producer, Consumer, Fence      uint32
	Required, Completed                  uint64
	Generation, Shader                   uint64
	Index, Output, UV, Blend, Candidates uint32
}

type RenderDiagnosticState struct {
	Mode                   uint8
	Recording              bool
	ElapsedMS              uint32
	Failures, Dependencies uint64
	NextAfter              uint64
	More                   bool
	Reasons                []RenderReason
	Events                 []RenderEvent
}

func (RenderDiagnosticState) Type() MessageType { return TypeRenderDiagnosticState }

func (m RenderDiagnosticState) encode(e *encoder) {
	e.u8(m.Mode)
	e.bool(m.Recording)
	e.u32(m.ElapsedMS)
	e.u64(m.Failures)
	e.u64(m.Dependencies)
	e.u64(m.NextAfter)
	e.bool(m.More)
	e.count16(len(m.Reasons))
	for _, reason := range m.Reasons {
		e.str(reason.Stage)
		e.str(reason.Reason)
		e.u16(reason.Count)
	}
	e.count16(len(m.Events))
	for _, event := range m.Events {
		e.u64(event.Sequence)
		e.u64(event.Frame)
		e.u32(event.ElapsedMS)
		e.str(event.Stage)
		e.str(event.Reason)
		e.u32(event.List)
		e.u32(event.Producer)
		e.u32(event.Consumer)
		e.u32(event.Fence)
		e.u64(event.Required)
		e.u64(event.Completed)
		if m.Mode == DiagnosticsLOD {
			e.u64(event.Generation)
			e.u64(event.Shader)
			e.u32(event.Index)
			e.u32(event.Output)
			e.u32(event.UV)
			e.u32(event.Blend)
			e.u32(event.Candidates)
		}
	}
}
