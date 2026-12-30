package gamelink

import "fmt"

type MessageType uint16

const (
	TypeHello                MessageType = 0x0001
	TypeHelloReply           MessageType = 0x0002
	TypePing                 MessageType = 0x0003
	TypePong                 MessageType = 0x0004
	TypeError                MessageType = 0x00FF
	TypeGetVars              MessageType = 0x0010
	TypeVarsReply            MessageType = 0x0011
	TypeSetVars              MessageType = 0x0012
	TypeVarsApplied          MessageType = 0x0013
	TypeBeginTrial           MessageType = 0x0014
	TypeEndTrial             MessageType = 0x0015
	TypeTrialState           MessageType = 0x0016
	TypeEvent                MessageType = 0x0020
	TypeGetToggleLocks       MessageType = 0x0030
	TypeToggleLocks          MessageType = 0x0031
	TypeSetToggleLock        MessageType = 0x0032
	TypeToggleLockApplied    MessageType = 0x0033
	TypeGetActiveMods        MessageType = 0x0040
	TypeActiveModsReply      MessageType = 0x0041
	TypeGetKeyBindings       MessageType = 0x0050
	TypeKeyBindingsReply     MessageType = 0x0051
	TypeWatchVars            MessageType = 0x0052
	TypeWatchVarsReply       MessageType = 0x0053
	TypeVarChanged           MessageType = 0x0054
	TypeTriggerBinding       MessageType = 0x0055
	TypeBindingTriggered     MessageType = 0x0056
	TypeGetTriggerBindings   MessageType = 0x0057
	TypeTriggerBindingsReply MessageType = 0x0058
	TypeGetSweepBindings     MessageType = 0x0059
	TypeSweepBindingsReply   MessageType = 0x005a
	TypeReloadConfig         MessageType = 0x0060
	TypeReloadQueued         MessageType = 0x0061
	TypeGetDiagnostics       MessageType = 0x0062
	TypeDiagnosticsReply     MessageType = 0x0063
	TypeHunt                 MessageType = 0x0070
	TypeHuntState            MessageType = 0x0071
	TypeAnalyse              MessageType = 0x0072
	TypeAnalysisState        MessageType = 0x0073
	TypeProfile              MessageType = 0x0074
	TypeProfileState         MessageType = 0x0075

	TypeShaderAnalysis        MessageType = 0x0078
	TypeShaderAnalysisState   MessageType = 0x0079
	TypeShaderQuery           MessageType = 0x007A
	TypeShaderCompare         MessageType = 0x007B
	TypeShaderRule            MessageType = 0x007C
	TypeShaderPage            MessageType = 0x007D
	TypeShaderArtifact        MessageType = 0x007E
	TypeShaderCancelRequest   MessageType = 0x007F
	TypeRenderDiagnostics     MessageType = 0x0076
	TypeRenderDiagnosticState MessageType = 0x0077

	TypeOverlaySurface    MessageType = 0x0200
	TypeOverlaySetTexture MessageType = 0x0201
	TypeOverlayTextureSet MessageType = 0x0202
	TypeOverlayFrame      MessageType = 0x0203
	TypeOverlayCapture    MessageType = 0x0204
	TypeOverlayCaptured   MessageType = 0x0205
	TypeOverlayInput      MessageType = 0x0206
)

type RenderAPI uint8

const (
	RenderD3D11  RenderAPI = 1
	RenderD3D12  RenderAPI = 2
	RenderVulkan RenderAPI = 3
)

type Capability uint64

const (
	CapabilityVars           Capability = 1 << 0
	CapabilityOverlay        Capability = 1 << 2
	CapabilityToggleLock     Capability = 1 << 3
	CapabilityActiveMods     Capability = 1 << 4
	CapabilityKeyBindings    Capability = 1 << 5
	CapabilityReload         Capability = 1 << 6
	CapabilityTrial          Capability = 1 << 7
	CapabilitySharedWatch    Capability = 1 << 8
	CapabilityHunting        Capability = 1 << 9
	CapabilityAnalysis       Capability = 1 << 10
	CapabilityProfile        Capability = 1 << 11
	CapabilityTriggerBinding Capability = 1 << 12
	CapabilitySweepBindings  Capability = 1 << 13
	CapabilityBindingResult  Capability = 1 << 14

	// Bit 15 identified the development build that returned full snapshots.
	CapabilityRenderDiagnostics Capability = 1 << 16
	CapabilityShaderAnalysis    Capability = 1 << 17
	CapabilityLODDiagnostics    Capability = 1 << 18
)

type OverrideKind uint8

const (
	OverrideTexture OverrideKind = 1
	OverrideShader  OverrideKind = 2
)

type KeyBindingKind uint8

const (
	KeyBindingActivate KeyBindingKind = 1
	KeyBindingHold     KeyBindingKind = 2
	KeyBindingToggle   KeyBindingKind = 3
	KeyBindingCycle    KeyBindingKind = 4
)

type WatchVarsMode uint8

const (
	WatchVarsOff             WatchVarsMode = 0
	WatchVarsKeyBound        WatchVarsMode = 1
	WatchVarsExplicit        WatchVarsMode = 2
	WatchVarsAdditional      WatchVarsMode = 3
	WatchVarsClearAdditional WatchVarsMode = 4
)

type VarChangeSource uint8

const (
	VarChangeKey     VarChangeSource = 1
	VarChangeScript  VarChangeSource = 2
	VarChangeDesktop VarChangeSource = 3
)

const ReloadFlagWipeUserConfig uint8 = 1 << 0

type DiagnosticLevel uint8

const (
	DiagnosticInfo    DiagnosticLevel = 1
	DiagnosticNotice  DiagnosticLevel = 2
	DiagnosticWarning DiagnosticLevel = 3
	DiagnosticError   DiagnosticLevel = 4
)

const (
	ErrorUnsupportedVersion = "UNSUPPORTED_VERSION"
	ErrorBusy               = "BUSY"
	ErrorOverlayOpenFailed  = "OVERLAY_OPEN_FAILED"
	ErrorAdapterMismatch    = "ADAPTER_MISMATCH"
)

type EventKind uint16

const (
	EventReloaded          EventKind = 1
	EventShutdown          EventKind = 2
	EventToggleLockBlocked EventKind = 3
	EventQueueOverflow     EventKind = 4
	EventTrialEnded        EventKind = 5
	EventHuntingChanged    EventKind = 6
	EventAnalysisChanged   EventKind = 7
)

type Message interface {
	Type() MessageType
	encode(e *encoder)
}

type Hello struct {
	Client     string
	MinVersion uint16
	MaxVersion uint16
}

type HelloReply struct {
	Version        uint16
	DLLVersion     string
	PID            uint32
	ExePath        string
	ImporterFolder string
	RenderAPI      RenderAPI
	Capabilities   Capability
}

type Ping struct{ Nonce uint64 }

type Pong struct{ Nonce uint64 }

// ErrorReply answers the request with the same ID; Code is one of the codes in
// PROTOCOL.md.
type ErrorReply struct {
	Code   string
	Detail string
}

type GetVars struct{ Names []string }

type Var struct {
	Name   string
	Exists bool
	Value  float32
}

type VarsReply struct {
	Values          []Var
	ReceiveSequence uint64 `json:"-"`
}

type Assign struct {
	Name  string
	Value float32
}

type SetVars struct{ Vars []Assign }

type BeginTrial struct {
	ID         uint64
	DurationMS uint32
	Vars       []Assign
}

type EndTrial struct{ ID uint64 }

type TrialStatus uint8

const (
	TrialActive   TrialStatus = 1
	TrialEnded    TrialStatus = 2
	TrialExpired  TrialStatus = 3
	TrialReloaded TrialStatus = 4
)

type TrialState struct {
	ReceiveSequence uint64 `json:"-"`
	ID              uint64
	Frame           uint64
	Status          TrialStatus
	Preserved       []string
}

type VarsApplied struct {
	Frame           uint64
	Values          []Var
	ReceiveSequence uint64 `json:"-"`
}

type GetToggleLocks struct{}

type ToggleLocks struct{ Directories []string }

type SetToggleLock struct {
	Directory string
	Locked    bool
}

type ToggleLockApplied SetToggleLock

type GetActiveMods struct{ WindowFrames uint32 }

type ActiveMod struct {
	IniPath   string
	LastFrame uint64
	HitCount  uint32
}

type ActiveConflict struct {
	Kind      OverrideKind
	Hash      uint64
	LastFrame uint64
	IniPaths  []string
}

type ActiveModsReply struct {
	Frame     uint64
	Mods      []ActiveMod
	Conflicts []ActiveConflict
}

type GetKeyBindings struct {
	ActiveOnly   bool
	WindowFrames uint32
}

type KeyBindingVar struct {
	Name         string
	CurrentValue float32
	CycleValues  []float32
}

type KeyBinding struct {
	ID            uint64
	Transitioning bool
	Conditional   *bool
	Section       string
	IniPath       string
	Kind          KeyBindingKind
	Active        bool
	ConditionMet  bool
	ToggleLocked  bool
	Keys          []string
	BackKeys      []string
	CurrentIndex  int32
	Vars          []KeyBindingVar
}

type KeyBindingsReply struct {
	ReceiveSequence uint64 `json:"-"`
	Frame           uint64
	Bindings        []KeyBinding
}

type GetTriggerBindings GetKeyBindings
type TriggerBindingsReply KeyBindingsReply
type GetSweepBindings GetKeyBindings
type SweepBindingsReply KeyBindingsReply

type BindingAction uint8

const (
	BindingPress BindingAction = iota + 1
	BindingNext
	BindingPrevious
	BindingHold
	BindingRelease
	BindingCheck
)

type TriggerBinding struct {
	ID, Operation uint64
	Action        BindingAction
	HoldMS        uint32
	ExpectedIndex int32
}

type BindingTriggered struct {
	Frame         uint64
	Before, After int32
	Transitioning bool
}

type WatchVars struct {
	Mode  WatchVarsMode
	Names []string
}

type WatchVarsReply struct {
	Mode         WatchVarsMode
	WatchedCount uint32
}

type VarChange struct {
	Name       string
	OldValue   float32
	NewValue   float32
	IniPath    string
	KeySection string
	CycleMax   *float32
}

type VarChanged struct {
	Frame           uint64
	Source          VarChangeSource
	Changes         []VarChange
	ReceiveSequence uint64 `json:"-"`
}

type ReloadConfig struct{ Flags uint8 }

type ReloadQueued struct {
	Frame           uint64
	ReceiveSequence uint64 `json:"-"`
}

type GetDiagnostics struct{}

type Diagnostic struct {
	Level   DiagnosticLevel
	IniPath string
	Line    uint32
	Section string
	Message string
}

type DiagnosticsReply struct {
	ReloadFrame    uint64
	LoadDurationMs uint32
	LoadedInis     uint32
	Diagnostics    []Diagnostic
}

type Event struct {
	Kind            EventKind
	Frame           uint64
	ReceiveSequence uint64 `json:"-"`
}

// OverlaySurface describes the swap chain the overlay is drawn on; Width 0 means it is gone.
type OverlaySurface struct {
	HWND     uint32
	Width    uint32
	Height   uint32
	DPI      uint32
	LUIDLow  uint32
	LUIDHigh int32
}

type OverlayTextureKind uint8

const (
	OverlayTextureNone    OverlayTextureKind = 0
	OverlayTextureKMT     OverlayTextureKind = 1
	OverlayTextureSection OverlayTextureKind = 2
)

type OverlaySetTexture struct {
	Kind    OverlayTextureKind
	Handle  uint32
	Section string
	Width   uint32
	Height  uint32
}

type OverlayTextureSet struct{}

type OverlayFrame struct{ Seq uint64 }

type OverlayCursor uint8

const (
	OverlayCursorArrow OverlayCursor = iota
	OverlayCursorIBeam
	OverlayCursorHand
	OverlayCursorResizeH
	OverlayCursorResizeV
	OverlayCursorNotAllowed
	OverlayCursorWait
)

type OverlayCapture struct {
	Capture bool
	Cursor  OverlayCursor
}

type OverlayCaptured struct{}

type OverlayInputKind uint8

const (
	OverlayInputMove         OverlayInputKind = 1
	OverlayInputButton       OverlayInputKind = 2
	OverlayInputWheel        OverlayInputKind = 3
	OverlayInputKey          OverlayInputKind = 4
	OverlayInputChar         OverlayInputKind = 5
	OverlayInputCaptureEnded OverlayInputKind = 6
)

// Modifier bits of OverlayInput.Mods.
const (
	OverlayModShift uint32 = 1 << iota
	OverlayModCtrl
	OverlayModAlt
	OverlayModWin
)

// OverlayInput is game window input forwarded while the desktop captures it. For
// a wheel, Button 0 is the vertical axis and 1 the horizontal one.
type OverlayInput struct {
	Kind   OverlayInputKind
	X      int32
	Y      int32
	Button uint8
	Down   bool
	Delta  int16
	VK     uint16
	Scan   uint16
	Mods   uint32
	Rune   uint32
}

func (Hello) Type() MessageType                { return TypeHello }
func (HelloReply) Type() MessageType           { return TypeHelloReply }
func (Ping) Type() MessageType                 { return TypePing }
func (Pong) Type() MessageType                 { return TypePong }
func (ErrorReply) Type() MessageType           { return TypeError }
func (GetVars) Type() MessageType              { return TypeGetVars }
func (VarsReply) Type() MessageType            { return TypeVarsReply }
func (SetVars) Type() MessageType              { return TypeSetVars }
func (VarsApplied) Type() MessageType          { return TypeVarsApplied }
func (BeginTrial) Type() MessageType           { return TypeBeginTrial }
func (EndTrial) Type() MessageType             { return TypeEndTrial }
func (TrialState) Type() MessageType           { return TypeTrialState }
func (GetToggleLocks) Type() MessageType       { return TypeGetToggleLocks }
func (ToggleLocks) Type() MessageType          { return TypeToggleLocks }
func (SetToggleLock) Type() MessageType        { return TypeSetToggleLock }
func (ToggleLockApplied) Type() MessageType    { return TypeToggleLockApplied }
func (GetActiveMods) Type() MessageType        { return TypeGetActiveMods }
func (ActiveModsReply) Type() MessageType      { return TypeActiveModsReply }
func (GetKeyBindings) Type() MessageType       { return TypeGetKeyBindings }
func (KeyBindingsReply) Type() MessageType     { return TypeKeyBindingsReply }
func (GetTriggerBindings) Type() MessageType   { return TypeGetTriggerBindings }
func (TriggerBindingsReply) Type() MessageType { return TypeTriggerBindingsReply }
func (GetSweepBindings) Type() MessageType     { return TypeGetSweepBindings }
func (SweepBindingsReply) Type() MessageType   { return TypeSweepBindingsReply }
func (TriggerBinding) Type() MessageType       { return TypeTriggerBinding }
func (BindingTriggered) Type() MessageType     { return TypeBindingTriggered }
func (WatchVars) Type() MessageType            { return TypeWatchVars }
func (WatchVarsReply) Type() MessageType       { return TypeWatchVarsReply }
func (VarChanged) Type() MessageType           { return TypeVarChanged }
func (ReloadConfig) Type() MessageType         { return TypeReloadConfig }
func (ReloadQueued) Type() MessageType         { return TypeReloadQueued }
func (GetDiagnostics) Type() MessageType       { return TypeGetDiagnostics }
func (DiagnosticsReply) Type() MessageType     { return TypeDiagnosticsReply }
func (Event) Type() MessageType                { return TypeEvent }

func (OverlaySurface) Type() MessageType    { return TypeOverlaySurface }
func (OverlaySetTexture) Type() MessageType { return TypeOverlaySetTexture }
func (OverlayTextureSet) Type() MessageType { return TypeOverlayTextureSet }
func (OverlayFrame) Type() MessageType      { return TypeOverlayFrame }
func (OverlayCapture) Type() MessageType    { return TypeOverlayCapture }
func (OverlayCaptured) Type() MessageType   { return TypeOverlayCaptured }
func (OverlayInput) Type() MessageType      { return TypeOverlayInput }

func (m OverlaySurface) encode(e *encoder) {
	e.u32(m.HWND)
	e.u32(m.Width)
	e.u32(m.Height)
	e.u32(m.DPI)
	e.u32(m.LUIDLow)
	e.u32(uint32(m.LUIDHigh))
}

func (m OverlaySetTexture) encode(e *encoder) {
	e.u8(uint8(m.Kind))
	e.u32(m.Handle)
	e.str(m.Section)
	e.u32(m.Width)
	e.u32(m.Height)
}

func (OverlayTextureSet) encode(*encoder) {}
func (m OverlayFrame) encode(e *encoder)  { e.u64(m.Seq) }

func (m OverlayCapture) encode(e *encoder) {
	e.bool(m.Capture)
	e.u8(uint8(m.Cursor))
}

func (OverlayCaptured) encode(*encoder) {}

func (m OverlayInput) encode(e *encoder) {
	e.u8(uint8(m.Kind))
	e.u32(uint32(m.X))
	e.u32(uint32(m.Y))
	e.u8(m.Button)
	e.bool(m.Down)
	e.u16(uint16(m.Delta))
	e.u16(m.VK)
	e.u16(m.Scan)
	e.u32(m.Mods)
	e.u32(m.Rune)
}

func (m Hello) encode(e *encoder) {
	e.str(m.Client)
	e.u16(m.MinVersion)
	e.u16(m.MaxVersion)
}

func (m HelloReply) encode(e *encoder) {
	e.u16(m.Version)
	e.str(m.DLLVersion)
	e.u32(m.PID)
	e.str(m.ExePath)
	e.str(m.ImporterFolder)
	e.u8(uint8(m.RenderAPI))
	e.u64(uint64(m.Capabilities))
}

func (m Ping) encode(e *encoder) { e.u64(m.Nonce) }
func (m Pong) encode(e *encoder) { e.u64(m.Nonce) }

func (m ErrorReply) encode(e *encoder) {
	e.str(m.Code)
	e.str(m.Detail)
}

func (m GetVars) encode(e *encoder) {
	e.count16(len(m.Names))
	for _, name := range m.Names {
		e.str(name)
	}
}

func (m VarsReply) encode(e *encoder) { encodeVars(e, m.Values) }

func (m SetVars) encode(e *encoder) {
	e.count16(len(m.Vars))
	for _, v := range m.Vars {
		e.str(v.Name)
		e.f32(v.Value)
	}
}

func (m BeginTrial) encode(e *encoder) {
	e.u64(m.ID)
	e.u32(m.DurationMS)
	SetVars{Vars: m.Vars}.encode(e)
}

func (m EndTrial) encode(e *encoder) { e.u64(m.ID) }

func (m TrialState) encode(e *encoder) {
	e.u64(m.ID)
	e.u64(m.Frame)
	e.u8(uint8(m.Status))
	e.count16(len(m.Preserved))
	for _, name := range m.Preserved {
		e.str(name)
	}
}

func (m VarsApplied) encode(e *encoder) {
	e.u64(m.Frame)
	encodeVars(e, m.Values)
}

func encodeVars(e *encoder, values []Var) {
	e.count16(len(values))
	for _, v := range values {
		e.str(v.Name)
		e.bool(v.Exists)
		e.f32(v.Value)
	}
}

func (GetToggleLocks) encode(*encoder) {}

func (m ToggleLocks) encode(e *encoder) {
	e.count16(len(m.Directories))
	for _, directory := range m.Directories {
		e.str(directory)
	}
}

func (m SetToggleLock) encode(e *encoder) {
	e.str(m.Directory)
	e.bool(m.Locked)
}

func (m ToggleLockApplied) encode(e *encoder) { SetToggleLock(m).encode(e) }

func (m GetActiveMods) encode(e *encoder) { e.u32(m.WindowFrames) }

func (m ActiveModsReply) encode(e *encoder) {
	e.u64(m.Frame)
	e.count16(len(m.Mods))
	for _, mod := range m.Mods {
		e.str(mod.IniPath)
		e.u64(mod.LastFrame)
		e.u32(mod.HitCount)
	}
	e.count16(len(m.Conflicts))
	for _, c := range m.Conflicts {
		e.u8(uint8(c.Kind))
		e.u64(c.Hash)
		e.u64(c.LastFrame)
		e.count16(len(c.IniPaths))
		for _, p := range c.IniPaths {
			e.str(p)
		}
	}
}

func (m GetKeyBindings) encode(e *encoder) {
	e.bool(m.ActiveOnly)
	e.u32(m.WindowFrames)
}

func (m TriggerBinding) encode(e *encoder) {
	e.u64(m.ID)
	e.u64(m.Operation)
	e.u8(uint8(m.Action))
	e.u32(m.HoldMS)
	e.u32(uint32(m.ExpectedIndex))
}

func (m BindingTriggered) encode(e *encoder) {
	e.u64(m.Frame)
	e.u32(uint32(m.Before))
	e.u32(uint32(m.After))
	e.bool(m.Transitioning)
}

func (m GetTriggerBindings) encode(e *encoder)   { GetKeyBindings(m).encode(e) }
func (m KeyBindingsReply) encode(e *encoder)     { m.encodeBindings(e, m.Type()) }
func (m TriggerBindingsReply) encode(e *encoder) { KeyBindingsReply(m).encodeBindings(e, m.Type()) }
func (m GetSweepBindings) encode(e *encoder)     { GetKeyBindings(m).encode(e) }
func (m SweepBindingsReply) encode(e *encoder)   { KeyBindingsReply(m).encodeBindings(e, m.Type()) }

func (m KeyBindingsReply) encodeBindings(e *encoder, kind MessageType) {
	e.u64(m.Frame)
	e.count16(len(m.Bindings))
	for _, b := range m.Bindings {
		if kind != TypeKeyBindingsReply {
			e.u64(b.ID)
			e.bool(b.Transitioning)
		}
		if kind == TypeSweepBindingsReply {
			if b.Conditional == nil {
				e.fail("missing sweep condition metadata")
				return
			}
			e.bool(*b.Conditional)
		}
		e.str(b.Section)
		e.str(b.IniPath)
		e.u8(uint8(b.Kind))
		e.bool(b.Active)
		e.bool(b.ConditionMet)
		e.bool(b.ToggleLocked)
		e.count8(len(b.Keys))
		for _, k := range b.Keys {
			e.str(k)
		}
		e.count8(len(b.BackKeys))
		for _, k := range b.BackKeys {
			e.str(k)
		}
		e.u32(uint32(b.CurrentIndex))
		e.count8(len(b.Vars))
		for _, v := range b.Vars {
			e.str(v.Name)
			e.f32(v.CurrentValue)
			e.count16(len(v.CycleValues))
			for _, cv := range v.CycleValues {
				e.f32(cv)
			}
		}
	}
}

func (m WatchVars) encode(e *encoder) {
	e.u8(uint8(m.Mode))
	e.count16(len(m.Names))
	for _, name := range m.Names {
		e.str(name)
	}
}

func (m WatchVarsReply) encode(e *encoder) {
	e.u8(uint8(m.Mode))
	e.u32(m.WatchedCount)
}

func (m VarChanged) encode(e *encoder) {
	e.u64(m.Frame)
	e.u8(uint8(m.Source))
	e.count16(len(m.Changes))
	for _, c := range m.Changes {
		e.str(c.Name)
		e.f32(c.OldValue)
		e.f32(c.NewValue)
		e.str(c.IniPath)
		e.str(c.KeySection)
		e.bool(c.CycleMax != nil)
		if c.CycleMax != nil {
			e.f32(*c.CycleMax)
		}
	}
}

func (m ReloadConfig) encode(e *encoder) { e.u8(m.Flags) }
func (m ReloadQueued) encode(e *encoder) { e.u64(m.Frame) }
func (GetDiagnostics) encode(*encoder)   {}

func (m DiagnosticsReply) encode(e *encoder) {
	e.u64(m.ReloadFrame)
	e.u32(m.LoadDurationMs)
	e.u32(m.LoadedInis)
	e.count16(len(m.Diagnostics))
	for _, d := range m.Diagnostics {
		e.u8(uint8(d.Level))
		e.str(d.IniPath)
		e.u32(d.Line)
		e.str(d.Section)
		e.str(d.Message)
	}
}

func (m Event) encode(e *encoder) {
	e.u16(uint16(m.Kind))
	e.u64(m.Frame)
}

// Encode builds the frame of a message.
func Encode(requestID uint32, m Message) (Frame, error) {
	e := encoder{}
	m.encode(&e)
	if e.err != nil {
		return Frame{}, fmt.Errorf("encode %T: %w", m, e.err)
	}
	return Frame{Type: m.Type(), RequestID: requestID, Payload: e.buf}, nil
}

// Decode parses a frame's payload. A type it does not know returns
// ErrUnknownType, which receivers skip.
func Decode(frame Frame) (Message, error) {
	d := decoder{buf: frame.Payload}
	var m Message
	switch frame.Type {
	case TypeHello:
		m = Hello{Client: d.str(), MinVersion: d.u16(), MaxVersion: d.u16()}
	case TypeHelloReply:
		m = HelloReply{
			Version: d.u16(), DLLVersion: d.str(), PID: d.u32(), ExePath: d.str(), ImporterFolder: d.str(),
			RenderAPI: RenderAPI(d.u8()), Capabilities: Capability(d.u64()),
		}
	case TypePing:
		m = Ping{Nonce: d.u64()}
	case TypePong:
		m = Pong{Nonce: d.u64()}
	case TypeError:
		m = ErrorReply{Code: d.str(), Detail: d.str()}
	case TypeGetVars:
		names := make([]string, d.count16(2))
		for i := range names {
			names[i] = d.str()
		}
		m = GetVars{Names: names}
	case TypeVarsReply:
		m = VarsReply{Values: decodeVars(&d)}
	case TypeSetVars:
		m = SetVars{Vars: decodeAssignments(&d)}
	case TypeBeginTrial:
		m = BeginTrial{ID: d.u64(), DurationMS: d.u32(), Vars: decodeAssignments(&d)}
	case TypeEndTrial:
		m = EndTrial{ID: d.u64()}
	case TypeTrialState:
		state := TrialState{
			ID:        d.u64(),
			Frame:     d.u64(),
			Status:    TrialStatus(d.u8()),
			Preserved: make([]string, d.count16(2)),
		}
		for i := range state.Preserved {
			state.Preserved[i] = d.str()
		}
		m = state
	case TypeVarsApplied:
		frameNo := d.u64()
		m = VarsApplied{Frame: frameNo, Values: decodeVars(&d)}
	case TypeGetToggleLocks:
		m = GetToggleLocks{}
	case TypeToggleLocks:
		directories := make([]string, d.count16(2))
		for i := range directories {
			directories[i] = d.str()
		}
		m = ToggleLocks{Directories: directories}
	case TypeSetToggleLock:
		m = SetToggleLock{Directory: d.str(), Locked: d.bool()}
	case TypeToggleLockApplied:
		m = ToggleLockApplied{Directory: d.str(), Locked: d.bool()}
	case TypeGetActiveMods:
		m = GetActiveMods{WindowFrames: d.u32()}
	case TypeActiveModsReply:
		frameNo := d.u64()
		mods := make([]ActiveMod, d.count16(14))
		for i := range mods {
			mods[i] = ActiveMod{IniPath: d.str(), LastFrame: d.u64(), HitCount: d.u32()}
		}
		conflicts := make([]ActiveConflict, d.count16(19))
		for i := range conflicts {
			kind := OverrideKind(d.u8())
			hash := d.u64()
			lastFrame := d.u64()
			paths := make([]string, d.count16(2))
			for j := range paths {
				paths[j] = d.str()
			}
			conflicts[i] = ActiveConflict{Kind: kind, Hash: hash, LastFrame: lastFrame, IniPaths: paths}
		}
		m = ActiveModsReply{Frame: frameNo, Mods: mods, Conflicts: conflicts}
	case TypeGetKeyBindings:
		m = GetKeyBindings{ActiveOnly: d.bool(), WindowFrames: d.u32()}
	case TypeTriggerBinding:
		m = TriggerBinding{
			ID:            d.u64(),
			Operation:     d.u64(),
			Action:        BindingAction(d.u8()),
			HoldMS:        d.u32(),
			ExpectedIndex: int32(d.u32()),
		}
	case TypeBindingTriggered:
		m = BindingTriggered{Frame: d.u64(), Before: int32(d.u32()), After: int32(d.u32()), Transitioning: d.bool()}
	case TypeGetTriggerBindings:
		m = GetTriggerBindings{ActiveOnly: d.bool(), WindowFrames: d.u32()}
	case TypeGetSweepBindings:
		m = GetSweepBindings{ActiveOnly: d.bool(), WindowFrames: d.u32()}
	case TypeKeyBindingsReply, TypeTriggerBindingsReply, TypeSweepBindingsReply:
		frameNo := d.u64()
		bindings := make([]KeyBinding, d.count16(15))
		for i := range bindings {
			var id uint64
			var transitioning bool
			var conditional *bool
			if frame.Type != TypeKeyBindingsReply {
				id, transitioning = d.u64(), d.bool()
			}
			if frame.Type == TypeSweepBindingsReply {
				value := d.bool()
				conditional = &value
			}
			section := d.str()
			iniPath := d.str()
			kind := KeyBindingKind(d.u8())
			active := d.bool()
			condMet := d.bool()
			locked := d.bool()
			keys := make([]string, d.count8(2))
			for j := range keys {
				keys[j] = d.str()
			}
			backKeys := make([]string, d.count8(2))
			for j := range backKeys {
				backKeys[j] = d.str()
			}
			currentIndex := int32(d.u32())
			vars := make([]KeyBindingVar, d.count8(8))
			for j := range vars {
				name := d.str()
				curVal := d.f32()
				cycles := make([]float32, d.count16(4))
				for k := range cycles {
					cycles[k] = d.f32()
				}
				vars[j] = KeyBindingVar{Name: name, CurrentValue: curVal, CycleValues: cycles}
			}
			bindings[i] = KeyBinding{
				ID: id, Transitioning: transitioning, Conditional: conditional,
				Section: section, IniPath: iniPath, Kind: kind, Active: active,
				ConditionMet: condMet, ToggleLocked: locked, Keys: keys, BackKeys: backKeys,
				CurrentIndex: currentIndex, Vars: vars,
			}
		}
		reply := KeyBindingsReply{Frame: frameNo, Bindings: bindings}
		switch frame.Type {
		case TypeSweepBindingsReply:
			m = SweepBindingsReply(reply)
		case TypeTriggerBindingsReply:
			m = TriggerBindingsReply(reply)
		default:
			m = reply
		}
	case TypeWatchVars:
		mode := WatchVarsMode(d.u8())
		names := make([]string, d.count16(2))
		for i := range names {
			names[i] = d.str()
		}
		m = WatchVars{Mode: mode, Names: names}
	case TypeWatchVarsReply:
		m = WatchVarsReply{Mode: WatchVarsMode(d.u8()), WatchedCount: d.u32()}
	case TypeVarChanged:
		frameNo := d.u64()
		source := VarChangeSource(d.u8())
		changes := make([]VarChange, d.count16(15))
		for i := range changes {
			changes[i] = VarChange{
				Name: d.str(), OldValue: d.f32(), NewValue: d.f32(), IniPath: d.str(), KeySection: d.str(),
			}
			if d.bool() {
				maximum := d.f32()
				changes[i].CycleMax = &maximum
			}
		}
		m = VarChanged{Frame: frameNo, Source: source, Changes: changes}
	case TypeReloadConfig:
		m = ReloadConfig{Flags: d.u8()}
	case TypeReloadQueued:
		m = ReloadQueued{Frame: d.u64()}
	case TypeHunt:
		m = Hunt{
			Action: d.u8(),
			Kind:   d.u8(),
			Mode:   d.u8(),
			ID:     d.u64(),
			Target: d.u64(),
			Offset: d.u32(),
			Limit:  d.u16(),
		}
	case TypeHuntState:
		m = HuntState{
			Frame:     d.u64(),
			Enabled:   d.bool(),
			Busy:      d.bool(),
			Mode:      d.u8(),
			Supported: d.u16(),
			Total:     d.u32(),
			Selected:  decodeHuntTargets(&d),
			Visited:   decodeHuntTargets(&d),
			Related:   decodeHuntTargets(&d),
			Truncated: d.bool(),
		}
	case TypeAnalyse:
		m = Analyse{
			Action:       d.u8(),
			ID:           d.u64(),
			Frames:       d.u16(),
			Options:      d.u32(),
			FirstDraw:    d.u32(),
			LastDraw:     d.u32(),
			Shader:       d.u64(),
			MaxResources: d.u16(),
			ReadbackMB:   d.u16(),
		}
	case TypeAnalysisState:
		m = AnalysisState{
			Frame:         d.u64(),
			Ready:         d.bool(),
			Phase:         d.u8(),
			Options:       d.u32(),
			Requested:     d.u16(),
			Recorded:      d.u16(),
			Draws:         d.u32(),
			Matched:       d.u32(),
			Resources:     d.u32(),
			Missing:       d.u32(),
			ReservedBytes: d.u64(),
			Directory:     d.str(),
			Detail:        d.str(),
		}
	case TypeShaderAnalysis:
		var result ShaderAnalysis
		result.Action = d.u8()
		result.ID = d.u64()
		m = result
	case TypeShaderCancelRequest:
		m = ShaderCancelRequest{Target: d.u32()}
	case TypeShaderAnalysisState:
		var result ShaderAnalysisState
		result.Active = d.bool()
		result.Scan = d.u8()
		if result.Scan > ShaderScanFailed {
			return nil, ErrMalformed
		}
		result.Generation = d.u64()
		result.Registered = d.u32()
		result.Ready = d.u32()
		result.Pending = d.u32()
		result.Unsupported = d.u32()
		result.Insufficient = d.u32()
		result.Ambiguous = d.u32()
		result.Dropped = d.u32()
		result.Missing = d.u32()
		result.Retained = d.u64()
		m = result
	case TypeShaderQuery:
		var result ShaderQuery
		result.Upload = d.u64()
		result.Generation = d.u64()
		result.Reference = d.u64()
		result.Hash = d.u64()
		result.Stage = d.str()
		result.Format = d.str()
		result.Mode = d.u8()
		result.Near = d.bool()
		result.Inspect = d.bool()
		result.Outputs = d.str()
		result.Resources = d.str()
		result.CbBytes = d.str()
		result.Offset = d.u32()
		result.Limit = d.u16()
		result.Scope = make([]uint64, d.count16(8))
		for i := range result.Scope {
			result.Scope[i] = d.u64()
		}
		m = result
	case TypeShaderCompare:
		var result ShaderCompare
		result.Upload = d.u64()
		result.Reference = d.u64()
		result.Candidate = d.u64()
		result.Slots = d.str()
		m = result
	case TypeShaderRule:
		var result ShaderRule
		result.Upload = d.u64()
		result.Generation = d.u64()
		result.Mode = d.u8()
		result.Validate = d.bool()
		result.Offset = d.u32()
		result.Limit = d.u16()
		result.Include = make([]uint64, d.count16(8))
		for i := range result.Include {
			result.Include[i] = d.u64()
		}
		result.Exclude = make([]uint64, d.count16(8))
		for i := range result.Exclude {
			result.Exclude[i] = d.u64()
		}
		result.Review = make([]uint64, d.count16(8))
		for i := range result.Review {
			result.Review[i] = d.u64()
		}
		result.Scope = make([]uint64, d.count16(8))
		for i := range result.Scope {
			result.Scope[i] = d.u64()
		}
		m = result
	case TypeShaderPage:
		var result ShaderPage
		result.Generation = d.u64()
		result.Artifact = d.u64()
		result.Size = d.u32()
		result.Evaluated = d.u32()
		result.Total = d.u32()
		result.Expected = d.u32()
		result.Inconclusive = d.u32()
		result.Incomplete = d.bool()
		result.Stage = d.str()
		result.Tested = d.bool()
		result.Outputs = d.str()
		result.Resources = d.str()
		result.CbBytes = d.u32()
		result.CbUsed = d.u32()
		result.Rows = make([]ShaderRow, d.count16(64))
		for i := range result.Rows {
			item := &result.Rows[i]
			item.ID = d.u64()
			item.Hash = d.u64()
			item.Stage = d.str()
			item.Format = d.str()
			item.Entry = d.str()
			item.Status = d.str()
			item.Operations = d.u32()
			item.Portable = d.bool()
			item.Textures = d.u32()
			item.Samplers = d.u32()
			item.Constants = d.u32()
			item.ResourcesKnown = d.bool()
			item.Structured = d.u32()
			item.Raw = d.u32()
			item.Storage = d.u32()
			item.Outputs = d.str()
			item.Strict = d.bool()
			item.Family = d.bool()
			item.Decision = d.str()
			item.OperationOverlap = d.u16()
			item.TripleOverlap = d.u16()
		}
		result.Mappings = make([]ShaderSlot, d.count16(8))
		for i := range result.Mappings {
			item := &result.Mappings[i]
			item.Logical = d.u32()
			item.Physical = d.u32()
		}
		m = result
	case TypeShaderArtifact:
		var result ShaderArtifact
		result.ID = d.u64()
		result.Size = d.u32()
		result.Offset = d.u32()
		result.Data = d.take(int(d.u32()))
		m = result
	case TypeRenderDiagnostics:
		m = RenderDiagnostics{
			Action: d.u8(), ID: d.u64(), Mode: d.u8(), DurationMS: d.u32(),
			After: d.u64(), Limit: d.u16(), Queues: d.bool(),
		}
	case TypeRenderDiagnosticState:
		result := RenderDiagnosticState{
			Mode: d.u8(), Recording: d.bool(), ElapsedMS: d.u32(), Failures: d.u64(), Dependencies: d.u64(),
			NextAfter: d.u64(), More: d.bool(),
		}
		result.Reasons = make([]RenderReason, d.count16(6))
		for i := range result.Reasons {
			result.Reasons[i] = RenderReason{Stage: d.str(), Reason: d.str(), Count: d.u16()}
		}
		result.Events = make([]RenderEvent, d.count16(56))
		for i := range result.Events {
			result.Events[i] = RenderEvent{
				Sequence: d.u64(), Frame: d.u64(), ElapsedMS: d.u32(), Stage: d.str(), Reason: d.str(),
				List: d.u32(), Producer: d.u32(), Consumer: d.u32(), Fence: d.u32(),
				Required: d.u64(), Completed: d.u64(),
			}
			if result.Mode == DiagnosticsLOD {
				event := &result.Events[i]
				event.Generation, event.Shader = d.u64(), d.u64()
				event.Index, event.Output, event.UV, event.Blend, event.Candidates = d.u32(), d.u32(), d.u32(), d.u32(), d.u32()
			}
		}
		m = result
	case TypeProfile:
		m = Profile{
			Action:     d.u8(),
			ID:         d.u64(),
			Frames:     d.u16(),
			Warmup:     d.u16(),
			DurationMS: d.u32(),
			Flags:      d.u8(),
			Offset:     d.u16(),
			Limit:      d.u16(),
		}
	case TypeProfileState:
		result := ProfileState{
			Phase:         d.u8(),
			Flags:         d.u8(),
			Warmed:        d.u16(),
			Recorded:      d.u16(),
			CPUNS:         d.u64(),
			CPUValid:      d.bool(),
			Truncated:     d.bool(),
			IncompleteGPU: d.u32(),
			Offset:        d.u16(),
		}
		result.Samples = make([]ProfileFrame, d.count16(30))
		for i := range result.Samples {
			result.Samples[i] = ProfileFrame{
				Frame:        d.u64(),
				IntervalNS:   d.u64(),
				Draws:        d.u32(),
				MainCategory: d.u16(),
				MainNS:       d.u64(),
			}
		}
		result.Metrics = make([]ProfileMetric, d.count16(29))
		for i := range result.Metrics {
			result.Metrics[i] = ProfileMetric{
				Kind:     d.u8(),
				Category: d.u16(),
				Name:     d.str(),
				Calls:    d.u64(),
				TotalNS:  d.u64(),
				Bytes:    d.u64(),
			}
		}
		m = result
	case TypeGetDiagnostics:
		m = GetDiagnostics{}
	case TypeDiagnosticsReply:
		reloadFrame := d.u64()
		loadMs := d.u32()
		loadedInis := d.u32()
		diags := make([]Diagnostic, d.count16(11))
		for i := range diags {
			diags[i] = Diagnostic{
				Level: DiagnosticLevel(d.u8()), IniPath: d.str(), Line: d.u32(), Section: d.str(), Message: d.str(),
			}
		}
		m = DiagnosticsReply{
			ReloadFrame: reloadFrame, LoadDurationMs: loadMs, LoadedInis: loadedInis, Diagnostics: diags,
		}
	case TypeEvent:
		m = Event{Kind: EventKind(d.u16()), Frame: d.u64()}
	case TypeOverlaySurface:
		m = OverlaySurface{
			HWND: d.u32(), Width: d.u32(), Height: d.u32(), DPI: d.u32(), LUIDLow: d.u32(), LUIDHigh: int32(d.u32()),
		}
	case TypeOverlaySetTexture:
		m = OverlaySetTexture{
			Kind: OverlayTextureKind(d.u8()), Handle: d.u32(), Section: d.str(), Width: d.u32(), Height: d.u32(),
		}
	case TypeOverlayTextureSet:
		m = OverlayTextureSet{}
	case TypeOverlayFrame:
		m = OverlayFrame{Seq: d.u64()}
	case TypeOverlayCapture:
		m = OverlayCapture{Capture: d.bool(), Cursor: OverlayCursor(d.u8())}
	case TypeOverlayCaptured:
		m = OverlayCaptured{}
	case TypeOverlayInput:
		m = OverlayInput{
			Kind: OverlayInputKind(d.u8()), X: int32(d.u32()), Y: int32(d.u32()), Button: d.u8(), Down: d.bool(),
			Delta: int16(d.u16()), VK: d.u16(), Scan: d.u16(), Mods: d.u32(), Rune: d.u32(),
		}
	default:
		return nil, fmt.Errorf("%w %#04x", ErrUnknownType, uint16(frame.Type))
	}
	if err := d.finish(); err != nil {
		return nil, fmt.Errorf("decode %#04x: %w", uint16(frame.Type), err)
	}
	return m, nil
}

func decodeAssignments(d *decoder) []Assign {
	vars := make([]Assign, d.count16(6))
	for i := range vars {
		vars[i] = Assign{Name: d.str(), Value: d.f32()}
	}
	return vars
}

func decodeVars(d *decoder) []Var {
	values := make([]Var, d.count16(7))
	for i := range values {
		values[i] = Var{Name: d.str(), Exists: d.bool(), Value: d.f32()}
	}
	return values
}
