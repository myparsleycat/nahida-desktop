// Package gimifx holds the shared Genshin Impact shader mods and the INI
// editing that connects the parts of a mod to them.
package gimifx

import (
	"embed"
	"io/fs"

	"nahida.live/desktop/internal/modruntime"
)

const (
	Importer = "GIMI"

	RuntimeNormalFX    = "NormalFX"
	RuntimeOutlineTint = "OutlineTint"
	RuntimeSTFix       = "STFix"
	RuntimeStockingFX  = "StockingFX"
)

//go:embed runtime
var runtimeAssets embed.FS

// RuntimeSpecs lists the shader mods. Mods reach STFix, GlowFX and NormalFX by
// namespace, and GlowFX ships inside STFix, so the namespaces must not change.
func RuntimeSpecs() []modruntime.Spec {
	versions := []struct{ name, version string }{
		{RuntimeNormalFX, "1"},
		{RuntimeOutlineTint, "3"},
		{RuntimeSTFix, "38"},
		{RuntimeStockingFX, "27"},
	}
	specs := make([]modruntime.Spec, len(versions))
	for i, v := range versions {
		files, err := fs.Sub(runtimeAssets, "runtime/"+v.name)
		if err != nil {
			panic(err)
		}
		specs[i] = modruntime.Spec{
			Name: v.name, Version: v.version, Importers: []string{Importer}, Namespace: v.name, Files: files,
		}
	}
	return specs
}
