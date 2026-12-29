package xxmi

import (
	"context"
)

type CompatibilityChange struct {
	Importer, Component, Source, From, To, Reason string
}

type CompatibilityPlan struct {
	Changes     []CompatibilityChange
	SharedGames []string
	CustomGames []string
	Restart     bool
}

type CompatibilityChoice struct {
	Approved, Shared, ReplaceCustom bool
}

func (x *XXMI) UseCompatibilityPrompt(prompt func(context.Context, CompatibilityPlan) (CompatibilityChoice, error)) {
	x.compatibilityPrompt = prompt
}
