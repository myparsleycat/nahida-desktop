package shaders

import (
	"crypto/sha256"
	"fmt"

	"github.com/fxamacker/cbor/v2"
	"github.com/myparsleycat/fairy/d3d"
)

const viewerBundleVersion = 1

type Viewer struct {
	Version  int
	Checksum [sha256.Size]byte

	VS, PS, OpaquePS                     []byte
	EffectVS, EffectPS                   []byte
	BloomMSPS, BloomFilterPS, BloomPS    []byte
	OutlineVS, OutlinePS, ShadowVS       []byte
	EFMIDepthVS, EFMIDepthPS             []byte
	FloorVS, FloorPS                     []byte
	RingVS, RingPS, OverlayVS, OverlayPS []byte
}

type viewerEntry struct {
	code          *[]byte
	name, profile string
}

func (code *Viewer) entries() []viewerEntry {
	return []viewerEntry{
		{&code.VS, "vs_main", "vs_5_0"},
		{&code.PS, "ps_main", "ps_5_0"},
		{&code.OpaquePS, "ps_main_opaque", "ps_5_0"},
		{&code.EffectVS, "vs_effect", "vs_5_0"},
		{&code.EffectPS, "ps_effect", "ps_5_0"},
		{&code.BloomMSPS, "ps_bloom_msaa", "ps_5_0"},
		{&code.BloomFilterPS, "ps_bloom_filter", "ps_5_0"},
		{&code.BloomPS, "ps_bloom", "ps_5_0"},
		{&code.OutlineVS, "vs_outline", "vs_5_0"},
		{&code.OutlinePS, "ps_outline", "ps_5_0"},
		{&code.ShadowVS, "vs_shadow", "vs_5_0"},
		{&code.EFMIDepthVS, "vs_efmi_depth", "vs_5_0"},
		{&code.EFMIDepthPS, "ps_efmi_depth", "ps_5_0"},
		{&code.FloorVS, "vs_floor", "vs_5_0"},
		{&code.FloorPS, "ps_floor", "ps_5_0"},
		{&code.RingVS, "vs_ring", "vs_5_0"},
		{&code.RingPS, "ps_ring", "ps_5_0"},
		{&code.OverlayVS, "vs_overlay", "vs_5_0"},
		{&code.OverlayPS, "ps_overlay", "ps_5_0"},
	}
}

func (code *Viewer) checksum(source []byte) [sha256.Size]byte {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%x\n", sha256.Sum256(source))
	for _, entry := range code.entries() {
		_, _ = fmt.Fprintf(h, "%s %s %x\n", entry.name, entry.profile, sha256.Sum256(*entry.code))
	}
	return [sha256.Size]byte(h.Sum(nil))
}

func DecodeViewer(source, data []byte) (Viewer, bool) {
	var code Viewer
	if cbor.Unmarshal(data, &code) != nil || code.Version != viewerBundleVersion ||
		code.Checksum != code.checksum(source) {
		return Viewer{}, false
	}
	return code, true
}

func CompileViewer(source []byte) (Viewer, error) {
	code := Viewer{Version: viewerBundleVersion}
	for _, entry := range code.entries() {
		compiled, err := d3d.Compile(source, "model_viewer.hlsl", entry.name, entry.profile)
		if err != nil {
			return Viewer{}, fmt.Errorf("compile model viewer shader %s: %w", entry.name, err)
		}
		*entry.code = compiled
	}
	code.Checksum = code.checksum(source)
	return code, nil
}
