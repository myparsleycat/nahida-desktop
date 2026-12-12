//go:build docs_screenshots

package main

import (
	"context"
	"log"
	"time"

	"nahida.live/desktop/internal/ui"
)

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	err := ui.RenderDocumentation(ctx, "docs/public/screenshots")
	cancel()
	if err != nil {
		log.Fatal(err)
	}
}
