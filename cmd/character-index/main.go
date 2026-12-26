//go:build character_index

package main

import (
	"context"
	"log"
	"os"

	modelviewer "nahida.live/desktop/internal/tools/model_viewer"
)

func main() {
	if len(os.Args) != 2 {
		log.Fatal("usage: go run -tags nodynamic,character_index ./cmd/character-index <original-dir>")
	}
	if err := modelviewer.GenerateCharacterIndex(
		context.Background(),
		os.Args[1],
		"internal/tools/model_viewer/character_index",
	); err != nil {
		log.Fatal(err)
	}
}
