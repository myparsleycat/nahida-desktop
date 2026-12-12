package main

import (
	"log"
	"os"

	"github.com/fxamacker/cbor/v2"

	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/ui/shaders"
)

func main() {
	const base = "internal/ui/shaders/model_viewer"
	source, err := os.ReadFile(base + ".hlsl")
	if err != nil {
		log.Fatal(err)
	}
	code, err := shaders.CompileViewer(source)
	if err != nil {
		log.Fatal(err)
	}
	data, err := cbor.Marshal(code)
	if err != nil {
		log.Fatal(err)
	}
	if err := platform.WriteFileAtomic(base+".cbor", data, 0o644); err != nil {
		log.Fatal(err)
	}
}
