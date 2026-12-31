package ui

import (
	"context"
	"maps"
	"path/filepath"
	"slices"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/kit"

	"nahida.live/desktop/internal/xxmi"
)

const dependencyText = "page.setting.xxmi.dependencies."

func (s *Shell) dependenciesTab(ic *importerContext) []*fairy.El {
	const prefix = dependencyText
	if !ic.saved.value.Enabled || ic.installedFromOtherSource() ||
		ic.c.DependencyRenderer(ic.key) != ic.saved.value.DependencyRenderer(ic.key) ||
		normalizedFolder(ic.c.ImporterFolder) != normalizedFolder(ic.saved.value.ImporterFolder) {
		return []*fairy.El{fairy.Text(T(prefix + "saveFirst")).Wrap()}
	}
	q := fetch(s, &ic.p.dependencies, func(ctx context.Context) (xxmi.DependencyListing, error) {
		return s.deps.XXMI.ListDependencies(ctx, ic.key)
	})
	if !q.loaded && q.err == nil {
		return []*fairy.El{kit.Spinner(20)}
	}
	list := q.value
	header := fairy.Col().Gap(6)
	if q.err != nil {
		list = xxmi.DependencyListing{}
		header.Child(fairy.Row(
			fairy.Text(T(prefix+"failed")).Grow(1).Wrap().Color(kit.T().Destructive),
			kit.Button(T("page.setting.xxmi.dllVersionRetry"), q.invalidate, kit.Ghost),
		).Align(fairy.Center))
	} else if len(list.Packages) == 0 {
		header.Child(fairy.Text(T(prefix + "empty")).Wrap())
	} else {
		versionRow := fairy.Row(fairy.Text(T(prefix+"version", "version", list.Version)).Medium()).
			Gap(8).Align(fairy.Center)
		if !q.current {
			versionRow.Child(kit.Spinner(14))
		}
		header.Child(versionRow)
	}
	renderer := ic.c.DependencyRenderer(ic.key)
	choices := ic.saved.value.Dependencies[renderer]
	packages := slices.Clone(list.Packages)
	for id, on := range choices {
		if on && !slices.ContainsFunc(packages, func(p xxmi.DependencyPackage) bool { return p.ID == id }) {
			name := list.Applied[id]
			if name == "" {
				name = id
			}
			packages = append(packages, xxmi.DependencyPackage{ID: id, Name: name})
		}
	}
	if len(packages) == 0 {
		return []*fairy.El{header}
	}
	compare := s.nameCompare()
	slices.SortFunc(packages, func(a, b xxmi.DependencyPackage) int { return compare(a.Name, b.Name) })
	var rows []*fairy.El
	disabled := s.xxmi.guard.starting[ic.key] || s.xxmi.busy["save-importer:"+ic.key] || !ic.saved.current
	for _, pkg := range packages {
		enabled, decided := choices[pkg.ID]
		status := T(prefix + "undecided")
		switch {
		case enabled && len(pkg.APIs) == 0:
			status = T(prefix + "unavailable")
		case enabled && list.Blocked[pkg.ID] != "":
			status = T(prefix+"blocked", "path", list.Blocked[pkg.ID])
		case enabled && list.Applied[pkg.ID] == pkg.Name:
			status = T(prefix + "applied")
		case enabled:
			status = T(prefix + "notApplied")
		case decided:
			status = T(prefix + "off")
		}
		rows = append(rows, toggleRow(pkg.Name, status, enabled, func(on bool) {
			s.setImporterDependency(ic.key, renderer, pkg.ID, on)
		}, disabled))
	}
	header.Child(fairy.Text(T(prefix + "description")).Wrap().FontSize(12).Color(kit.T().MutedForeground))
	if len(list.Applied) > 0 {
		header.Child(
			kit.Button(
				T("page.setting.xxmi.modRuntimes.openFolder"),
				func() { s.openPath(filepath.Join(ic.c.ImporterFolder, "Mods", "nhd-deps")) },
				kit.Ghost,
				kit.Small,
			),
		)
	}
	return []*fairy.El{header, settingsGroup("", rows...)}
}

func (s *Shell) setImporterDependency(key, renderer, id string, on bool) {
	a := s.App
	busy := "save-importer:" + key
	if a.xxmiOperations.busy[busy] {
		return
	}
	a.xxmiOperations.busy[busy] = true
	a.backgroundXXMI(func(ctx context.Context) {
		err := a.deps.XXMI.SetImporterDependency(ctx, key, renderer, id, on)
		fairy.Go(func() {
			delete(a.xxmiOperations.busy, busy)
			if main := a.main; main != nil {
				config := keyed(main.xxmi.configs, key)
				if err == nil && config.loaded && config.value.DependencyRenderer(key) == renderer {
					config.value = cloneConfig(config.value)
					config.value.SetDependency(key, id, on)
				}
				config.invalidate()
				if page := &main.xxmi.importer; page.key == key {
					page.dependencies.invalidate()
				}
			}
			if err != nil {
				a.xxmiFail(err, "set-dependency", map[string]any{"importer": key, "dependency": id, "enabled": on}, "")
			}
		})
	})
}

type pendingDependencies struct {
	importer string
	items    []xxmi.DependencyPrompt
	selected map[string]bool
	answer   chan map[string]bool
}

func (a *App) askDependencies(ctx context.Context, key string, items []xxmi.DependencyPrompt) (map[string]bool, error) {
	p := &pendingDependencies{
		importer: key,
		items:    items,
		selected: map[string]bool{},
		answer:   make(chan map[string]bool, 1),
	}
	for _, item := range items {
		p.selected[item.ID] = true
	}
	var closed <-chan struct{}
	fairy.Do(func() {
		if a.main != nil {
			closed = a.main.ctx.Done()
			g := &a.xxmiOperations.guard
			g.dependencies = append(g.dependencies, p)
		}
	})
	if closed == nil {
		return nil, nil
	}
	select {
	case answer := <-p.answer:
		return answer, nil
	case <-ctx.Done():
	case <-closed:
	}
	fairy.Go(func() {
		g := &a.xxmiOperations.guard
		g.dependencies = slices.DeleteFunc(g.dependencies, func(item *pendingDependencies) bool { return item == p })
	})
	return nil, ctx.Err()
}

func (s *Shell) dependenciesDialog(cx *fairy.Cx, p *pendingDependencies) {
	g := &s.xxmi.guard
	finish := func(answer map[string]bool) {
		if len(g.dependencies) > 0 && g.dependencies[0] == p {
			g.dependencies = g.dependencies[1:]
			p.answer <- maps.Clone(answer)
		}
	}
	list := fairy.Col().Gap(8).MaxH(300).ScrollY()
	for _, item := range p.items {
		location := item.Paths[0]
		if len(item.Paths) > 1 {
			location = T(dependencyText+"moreLocations", "path", location, "count", len(item.Paths)-1)
		}
		list.Child(
			toggleRow(
				item.Name,
				location,
				p.selected[item.ID],
				func(on bool) { p.selected[item.ID] = on },
				false,
			),
		)
	}
	later := func() { finish(nil) }
	body := fairy.Col(list, xxmiDialogButtons(
		kit.Button(T(dependencyText+"later"), later, kit.Ghost),
		kit.Button(T(dependencyText+"decline"), func() {
			for id := range p.selected {
				p.selected[id] = false
			}
			finish(p.selected)
		}, kit.Ghost),
		kit.Button(T(dependencyText+"confirm"), func() { finish(p.selected) }),
	)).Gap(14)
	kit.ShowDialog(
		cx,
		kit.DialogProps{
			Title:       T(dependencyText+"question", "importer", p.importer),
			Description: T(dependencyText + "explain"),
			Body:        body,
			Width:       540,
			OnClose:     later,
			Key:         "xxmi.dependencies." + p.importer,
		},
	)
}
