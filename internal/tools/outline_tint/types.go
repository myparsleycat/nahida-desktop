package outlinetint

import "nahida.live/desktop/internal/modruntime"

type Inspection struct {
	ModPath string `json:"modPath"`
	// Runtime is the OutlineTint mod the parts need.
	Runtime modruntime.Status `json:"runtime"`
	Files   []File            `json:"files"`
}

type File struct {
	// Path is relative to the mod folder.
	Path  string `json:"path"`
	Parts []Part `json:"parts"`
}

type Part struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Section string `json:"section"`
	// Condition tells apart the toggle variants of one part.
	Condition string `json:"condition"`
	Line      int    `json:"line"`
	Enabled   bool   `json:"enabled"`
	// Mix is how far the outline moves from the game's color, 0, to the
	// clothes' color multiplied by Dark, 1.
	Mix  float64 `json:"mix"`
	Dark float64 `json:"dark"`
	// Custom marks an outline written by hand that the tool must not edit.
	Custom bool `json:"custom"`
}

type Change struct {
	Path    string  `json:"path"`
	PartID  string  `json:"partId"`
	Enabled bool    `json:"enabled"`
	Mix     float64 `json:"mix"`
	Dark    float64 `json:"dark"`
}

type ApplyInput struct {
	ModPath string   `json:"modPath"`
	Changes []Change `json:"changes"`
}
