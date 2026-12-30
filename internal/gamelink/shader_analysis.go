package gamelink

const (
	ShaderStatus uint8 = iota
	ShaderBegin
	ShaderEnd
	ShaderCancel
)

const (
	ShaderScanNotStarted uint8 = iota
	ShaderScanCollecting
	ShaderScanComplete
	ShaderScanCancelled
	ShaderScanFailed
)

type ShaderCancelRequest struct{ Target uint32 }

func (ShaderCancelRequest) Type() MessageType   { return TypeShaderCancelRequest }
func (m ShaderCancelRequest) encode(e *encoder) { e.u32(m.Target) }

type ShaderRow struct {
	ID                       uint64
	Hash                     uint64
	Stage                    string
	Format                   string
	Entry                    string
	Status                   string
	Operations               uint32
	Portable                 bool
	Textures                 uint32
	Samplers                 uint32
	Constants                uint32
	ResourcesKnown           bool
	Structured, Raw, Storage uint32
	Outputs                  string
	Strict                   bool
	Family                   bool
	Decision                 string
	OperationOverlap         uint16
	TripleOverlap            uint16
}

type ShaderSlot struct {
	Logical  uint32
	Physical uint32
}

type ShaderAnalysis struct {
	Action uint8
	ID     uint64
}

func (ShaderAnalysis) Type() MessageType { return TypeShaderAnalysis }

func (m ShaderAnalysis) encode(e *encoder) {
	e.u8(m.Action)
	e.u64(m.ID)
}

type ShaderAnalysisState struct {
	Active       bool
	Scan         uint8
	Generation   uint64
	Registered   uint32
	Ready        uint32
	Pending      uint32
	Unsupported  uint32
	Insufficient uint32
	Ambiguous    uint32
	Dropped      uint32
	Missing      uint32
	Retained     uint64
}

func (ShaderAnalysisState) Type() MessageType { return TypeShaderAnalysisState }

func (m ShaderAnalysisState) encode(e *encoder) {
	e.bool(m.Active)
	e.u8(m.Scan)
	e.u64(m.Generation)
	e.u32(m.Registered)
	e.u32(m.Ready)
	e.u32(m.Pending)
	e.u32(m.Unsupported)
	e.u32(m.Insufficient)
	e.u32(m.Ambiguous)
	e.u32(m.Dropped)
	e.u32(m.Missing)
	e.u64(m.Retained)
}

type ShaderQuery struct {
	Upload     uint64
	Generation uint64
	Reference  uint64
	Hash       uint64
	Stage      string
	Format     string
	Mode       uint8
	Near       bool
	Inspect    bool
	Outputs    string
	Resources  string
	CbBytes    string
	Offset     uint32
	Limit      uint16
	Scope      []uint64
}

func (ShaderQuery) Type() MessageType { return TypeShaderQuery }

func (m ShaderQuery) encode(e *encoder) {
	e.u64(m.Upload)
	e.u64(m.Generation)
	e.u64(m.Reference)
	e.u64(m.Hash)
	e.str(m.Stage)
	e.str(m.Format)
	e.u8(m.Mode)
	e.bool(m.Near)
	e.bool(m.Inspect)
	e.str(m.Outputs)
	e.str(m.Resources)
	e.str(m.CbBytes)
	e.u32(m.Offset)
	e.u16(m.Limit)
	e.count16(len(m.Scope))
	for _, item := range m.Scope {
		e.u64(item)
	}
}

type ShaderCompare struct {
	Upload    uint64
	Reference uint64
	Candidate uint64
	Slots     string
}

func (ShaderCompare) Type() MessageType { return TypeShaderCompare }

func (m ShaderCompare) encode(e *encoder) {
	e.u64(m.Upload)
	e.u64(m.Reference)
	e.u64(m.Candidate)
	e.str(m.Slots)
}

type ShaderRule struct {
	Upload     uint64
	Generation uint64
	Mode       uint8
	Validate   bool
	Offset     uint32
	Limit      uint16
	Include    []uint64
	Exclude    []uint64
	Review     []uint64
	Scope      []uint64
}

func (ShaderRule) Type() MessageType { return TypeShaderRule }

func (m ShaderRule) encode(e *encoder) {
	e.u64(m.Upload)
	e.u64(m.Generation)
	e.u8(m.Mode)
	e.bool(m.Validate)
	e.u32(m.Offset)
	e.u16(m.Limit)
	e.count16(len(m.Include))
	for _, item := range m.Include {
		e.u64(item)
	}
	e.count16(len(m.Exclude))
	for _, item := range m.Exclude {
		e.u64(item)
	}
	e.count16(len(m.Review))
	for _, item := range m.Review {
		e.u64(item)
	}
	e.count16(len(m.Scope))
	for _, item := range m.Scope {
		e.u64(item)
	}
}

type ShaderPage struct {
	Generation   uint64
	Artifact     uint64
	Size         uint32
	Evaluated    uint32
	Total        uint32
	Expected     uint32
	Inconclusive uint32
	Incomplete   bool
	Stage        string
	Tested       bool
	Outputs      string
	Resources    string
	CbBytes      uint32
	CbUsed       uint32
	Rows         []ShaderRow
	Mappings     []ShaderSlot
}

func (ShaderPage) Type() MessageType { return TypeShaderPage }

func (m ShaderPage) encode(e *encoder) {
	e.u64(m.Generation)
	e.u64(m.Artifact)
	e.u32(m.Size)
	e.u32(m.Evaluated)
	e.u32(m.Total)
	e.u32(m.Expected)
	e.u32(m.Inconclusive)
	e.bool(m.Incomplete)
	e.str(m.Stage)
	e.bool(m.Tested)
	e.str(m.Outputs)
	e.str(m.Resources)
	e.u32(m.CbBytes)
	e.u32(m.CbUsed)
	e.count16(len(m.Rows))
	for _, item := range m.Rows {
		e.u64(item.ID)
		e.u64(item.Hash)
		e.str(item.Stage)
		e.str(item.Format)
		e.str(item.Entry)
		e.str(item.Status)
		e.u32(item.Operations)
		e.bool(item.Portable)
		e.u32(item.Textures)
		e.u32(item.Samplers)
		e.u32(item.Constants)
		e.bool(item.ResourcesKnown)
		e.u32(item.Structured)
		e.u32(item.Raw)
		e.u32(item.Storage)
		e.str(item.Outputs)
		e.bool(item.Strict)
		e.bool(item.Family)
		e.str(item.Decision)
		e.u16(item.OperationOverlap)
		e.u16(item.TripleOverlap)
	}
	e.count16(len(m.Mappings))
	for _, item := range m.Mappings {
		e.u32(item.Logical)
		e.u32(item.Physical)
	}
}

type ShaderArtifact struct {
	ID     uint64
	Size   uint32
	Offset uint32
	Data   []uint8
}

func (ShaderArtifact) Type() MessageType { return TypeShaderArtifact }

func (m ShaderArtifact) encode(e *encoder) {
	e.u64(m.ID)
	e.u32(m.Size)
	e.u32(m.Offset)
	e.u32(uint32(len(m.Data)))
	e.buf = append(e.buf, m.Data...)
}
