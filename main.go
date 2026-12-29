package main

import (
	_ "embed"
	"log"
	"os"

	"nahida.live/desktop/internal/app"
	"nahida.live/desktop/internal/gamemcp"
	"nahida.live/desktop/internal/platform"
)

//go:embed build/appicon.png
var appIcon []byte

//go:embed compatibility.json
var compatibilityData []byte

func main() {
	if len(os.Args) > 1 && os.Args[1] == gamemcp.StdioFlag {
		if len(os.Args) != 3 {
			os.Exit(2)
		}
		if err := gamemcp.Relay(os.Args[2]); err != nil {
			log.Fatal(err)
		}
		return
	}
	if err := app.Run(appIcon, compatibilityData); err != nil {
		if dialogErr := platform.ShowStartupError(err); dialogErr != nil {
			log.Printf("failed to show startup error dialog: %v", dialogErr)
		}
		log.Fatal(err)
	}
}
