package compatibility

import (
	"strings"
	"testing"
)

func TestDeclarationContract(t *testing.T) {
	const data = `{"schema":1,"component":"importer:ZZMI","source":"myparsleycat","version":"1.5.3.10","provides":[],"requires":[{"target":"xxmi-libs","minVersion":"4.5.0","features":["vulkan"],"source":"myparsleycat"}]}`
	parse := func(raw string) (Manifest, error) { return Parse([]byte(raw), "importer:ZZMI", Fork, "1.5.3.10") }
	pkg, err := parse(data)
	if err != nil {
		t.Fatal(err)
	}
	dll := Manifest{
		Component: DLL,
		Version:   "4.5.0",
		Source:    Fork,
		Provides:  []string{"vulkan"},
		Requires:  []Requirement{{Target: pkg.Component, WhenSource: Fork, MinVersion: "1.5.3.2"}},
	}
	if err := Pair(dll, pkg); err != nil {
		t.Fatal(err)
	}
	dll.Version = "4.5.0-beta.1"
	if Pair(dll, pkg) == nil {
		t.Fatal("prerelease satisfied stable minimum")
	}
	dll.Version = "4.5.0"
	dll.Provides = nil
	if Pair(dll, pkg) == nil {
		t.Fatal("missing DLL capability accepted")
	}
	for _, change := range [][2]string{{"schema", "Schema"}, {`"schema":1`, `"schema":2,"schema":1`}, {"4.5.0", "4.5"}, {"4.5.0", "4.5.0.1"}, {"xxmi-libs", "importer:WWMI"}, {"vulkan", "Vulkan"}} {
		if _, err := parse(strings.Replace(data, change[0], change[1], 1)); err == nil {
			t.Errorf("accepted %q", change)
		}
	}
}
