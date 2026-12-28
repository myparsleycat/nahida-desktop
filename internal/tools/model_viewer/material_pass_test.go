package modelviewer

import "testing"

func TestMaterialPassEvidence(t *testing.T) {
	t.Parallel()
	for _, ini := range []string{
		"depth_write_mask = zero\no0 = ResourceColor\nblend = disable",
		"depth_write_mask = zero\nmask = 0\nmask[0] = 15\nblend[0] = ADD ONE ZERO",
	} {
		if isAuxiliaryMaterialPass(parseModINI("[CustomShaderColor]\n" + ini)[0]) {
			t.Errorf("discarded color pass %q", ini)
		}
	}
	pass := parseModINI("[CustomShaderLayer]\ndepth_write_mask = zero\ndepth_func = equal\no0 = ResourceColor\no1 = ResourceNormals\nod = ResourceDepth")[0]
	if !isAuxiliaryMaterialPass(pass) {
		t.Error("offscreen layer on prepass depth produced a second visible mesh")
	}
	ambiguous := parseModINI("[TextureOverrideBody]\nif ps-t2->format == 99\nendif\nif ps-t3->format == 99\nendif")[0]
	if got := materialFormats(ambiguous); len(got) != 0 {
		t.Errorf("conflicting main passes gave %v", got)
	}
	for _, guard := range []string{
		"ps-t7->format == 99 || $flag && ps-t5->format == 99",
		"ps-t7->format == 99 && ps-t8->format == 99",
		"ps-t7->format == 99 && ps-t7->format == 77",
	} {
		if got := materialGuard(guard); len(got) != 0 {
			t.Errorf("ambiguous %q gave %v", guard, got)
		}
	}
}
