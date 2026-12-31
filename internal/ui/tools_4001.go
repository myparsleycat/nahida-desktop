package ui

import (
	"context"
	"strings"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/icons/lucide"
	"github.com/myparsleycat/fairy/kit"
	"github.com/myparsleycat/fairy/motion"
	"github.com/myparsleycat/fairy/svg"

	"nahida.live/desktop/internal/tools"
	fixer4001 "nahida.live/desktop/internal/tools/fixer_4001"
)

const fixer4001ProgressEvent = "tools:4001FixerProgress"

var fixer4001Providers = []string{"SpectrumQT", "myparsleycat"}

// fixer4001Tool is the 4001 fixer. task is the running task ("build-dll", "diversify-dll", "restore-dll"), "" when
// idle; progress is a backend progress code, a locale key, or an error text.
type fixer4001Tool struct {
	started bool
	tab     string

	provider    string
	versions    []string
	versionsErr bool
	versionsSeq int
	version     string

	importer, importerKey string
	checked               string
	backupPath            string
	requiresElevation     bool

	task         string
	progress     string
	errorMessage string
	// received is set by the first progress event, which is newer than any state read in the background.
	received bool

	buildTools buildToolsPath
	git        gitSource
}

// gitSource is the build's Git choice. systemPath is the git.exe on PATH, "" when there is none.
type gitSource struct {
	loaded     bool
	loadFailed bool
	source     string
	systemPath string
	err        string
	busy       bool
}

// buildToolsPath is the Visual Studio Build Tools folder field. saved is the stored path, which locks the field
// until cleared.
type buildToolsPath struct {
	loaded bool
	draft  string
	saved  string
	err    string
	busy   bool
}

func (s *Shell) start4001Fixer() {
	f := &s.tools.fixer4001
	if f.started {
		return
	}
	f.started, f.tab, f.provider = true, "build", fixer4001Providers[0]
	s.load4001Versions()
	go func() {
		state := s.deps.Tools.FourThousandOneFixerGetState()
		fairy.Go(func() {
			if !f.received {
				f.task, f.progress, f.errorMessage = deref(state.ActiveTask), state.Progress, state.ErrorMessage
			}
		})
	}()
	s.background(func(ctx context.Context) {
		path, err := s.deps.Tools.FourThousandOneFixerGetBuildToolsPath(ctx)
		if err != nil {
			err = s.toolError(err, "4001-fixer.build-tools-path.load", nil)
		}
		fairy.Go(func() {
			b := &f.buildTools
			b.loaded = true
			if err != nil {
				b.err = err.Error()
				return
			}
			if saved := strings.TrimSpace(path); saved != "" {
				b.saved, b.draft = saved, saved
			}
		})
	})
	s.background(func(ctx context.Context) {
		source, err := s.deps.Tools.FourThousandOneFixerGetGitSource(ctx)
		if err != nil {
			err = s.toolError(err, "4001-fixer.git-source.load", nil)
		}
		fairy.Go(func() {
			g := &f.git
			g.loaded = true
			if err != nil {
				g.loadFailed, g.err = true, err.Error()
				return
			}
			g.source, g.systemPath = source.Source, source.SystemPath
		})
	})
}

func (s *Shell) on4001Progress(event tools.Fixer4001ProgressEvent) {
	f := &s.tools.fixer4001
	f.received = true
	f.progress, f.errorMessage = event.Code, event.ErrorMessage
	if event.Task != nil {
		f.task = *event.Task
	}
	if fixer4001.IsTerminalProgressCode(event.Code) {
		f.task = ""
		f.checked = ""
	}
}

func (s *Shell) load4001Versions() {
	f := &s.tools.fixer4001
	f.versionsSeq++
	seq, provider := f.versionsSeq, f.provider
	f.versions, f.version, f.versionsErr = nil, "", false
	s.background(func(ctx context.Context) {
		versions, err := s.deps.Tools.FourThousandOneFixerGetProviderReleases(ctx, provider)
		if err != nil {
			err = s.toolError(err, "4001-fixer.releases", map[string]any{"provider": provider})
		}
		fairy.Go(func() {
			if seq != f.versionsSeq {
				return
			}
			if err != nil {
				f.versionsErr = true
				return
			}
			f.versions = append([]string{}, versions...)
			if len(versions) > 0 {
				f.version = versions[0]
			}
		})
	})
}

// check4001Importer reads the selected importer's diversification backup and whether writing to it needs
// elevation, once per selection.
func (s *Shell) check4001Importer() {
	f := &s.tools.fixer4001
	if f.importer == "" || f.checked == f.importer {
		return
	}
	f.checked = f.importer
	importer := f.importer
	go func() {
		input := tools.Fixer4001PathInput{ImporterPath: &importer}
		state, err := s.deps.Tools.FourThousandOneFixerGetDiversificationState(input)
		access := s.deps.Tools.FourThousandOneFixerCheckImporterWriteAccess(input)
		fairy.Go(func() {
			if f.importer != importer {
				return
			}
			if err == nil {
				f.backupPath = deref(state.BackupPath)
			}
			f.requiresElevation = access.RequiresElevation
		})
	}()
}

func (s *Shell) fixer4001ToolPage(cx *fairy.Cx) *fairy.El {
	f := &s.tools.fixer4001
	const prefix = "page.tools.4001_fixer."
	s.start4001Fixer()

	data := fetch(s, &s.xxmi.data, s.deps.XXMI.GetXXMIData)
	if data.loaded {
		importer, key := "", ""
		for _, enabled := range data.value.EnabledImporters {
			if strings.EqualFold(enabled.Key, "GIMI") {
				importer, key = enabled.ImporterFolder, enabled.Key
				break
			}
		}
		if f.importer != importer {
			f.importer, f.importerKey, f.checked, f.backupPath, f.requiresElevation = importer, key, "", "", false
		}
	}
	s.check4001Importer()
	running := f.task != ""

	page := toolPage(toolHeading(T(prefix+"title"), T(prefix+"description"), nil))
	if data.loaded && f.importer == "" {
		page.Child(xxmiAlert(lucide.CircleAlert, false, "", T(prefix+"no_importer")))
	}
	if f.requiresElevation {
		page.Child(xxmiAlert(lucide.ShieldAlert, false, T(prefix+"system_folder_warning_title"),
			T(prefix+"system_folder_warning_description")))
	}
	tabs := fairy.Col(
		kit.Tabs(f.tab, []kit.Item{
			{Value: "build", Label: T(prefix + "build_tab"), Icon: lucide.Hammer},
			{Value: "diversify", Label: T(prefix + "obfuscate_tab"), Icon: lucide.ShieldCheck},
		}, func(tab string) { f.tab = tab }),
	).Gap(16)
	if f.tab == "diversify" {
		tabs.Child(s.fixer4001Diversify(running))
	} else {
		width, _ := cx.Size()
		tabs.Child(s.fixer4001Build(running, width >= toolsSidebarBreakpoint))
	}
	page.Child(tabs)
	if status := s.fixer4001Status(running); status != nil {
		page.Child(status)
	}
	return page
}

func (s *Shell) fixer4001Build(running, twoColumns bool) *fairy.El {
	f := &s.tools.fixer4001
	t := kit.T()
	const prefix = "page.tools.4001_fixer."

	providers := fairy.Row().Gap(8).Wrap().RowGap(8)
	for _, provider := range fixer4001Providers {
		providers.Child(fixerChip(provider, f.provider == provider, running, func() {
			if f.provider != provider {
				f.provider = provider
				s.load4001Versions()
			}
		}))
	}
	var versions *fairy.El
	switch {
	case f.versionsErr:
		versions = fairy.Row(fairy.Icon(lucide.CircleX).Size(12, 12), fairy.Text(T(prefix+"load_failed"))).Gap(8).
			Align(fairy.Center).FontSize(12).Color(t.Destructive).PadXY(12, 6)
	case f.versions == nil:
		versions = kit.LatticeStatus(kit.LatticeStatusProps{
			ID:       "tools.4001.versions:" + f.provider,
			Status:   kit.LatticeConnecting,
			Label:    T(prefix + "loading"),
			Grid:     3,
			Color:    t.MutedForeground,
			Size:     14,
			FontSize: 12,
		}).Color(t.MutedForeground).PadXY(12, 6)
	case len(f.versions) == 0:
		versions = fairy.Text(T(prefix+"no_versions")).FontSize(12).Color(t.MutedForeground).PadXY(12, 6)
	default:
		items := make([]kit.Item, 0, len(f.versions))
		for _, version := range f.versions {
			items = append(items, kit.Item{Value: version, Label: version})
		}
		versions = kit.Select("tools.4001.version", f.version, items, func(version string) { f.version = version },
			kit.Label(T(prefix+"version")), kit.Placeholder(T(prefix+"version")), kit.MaxHeight(256),
			kit.Disabled(running)).WFull().MaxW(144)
	}

	versionHint := T(prefix + "version_hint")
	requirements := fixer4001.RequirementsForRelease(f.provider, f.version)
	switch requirements.Toolset {
	case "v143":
		versionHint = T(prefix + "requires_v143")
	case "v145":
		versionHint = T(prefix+"requires_vs2026", "vs", requirements.MinimumMSBuild,
			"msvc", requirements.MinimumMSVC, "sdk", requirements.WindowsSDKVersion)
	}
	providerField := fairy.Col(fixerLabel(T(prefix+"provider")), providers).Gap(8).MinW(0)
	versionField := fairy.Col(
		fixerLabel(T(prefix+"version")),
		versions,
		fairy.Text(versionHint).FontSize(12).LineHeight(16).Color(t.MutedForeground).Wrap(),
	).Gap(8).MinW(0)
	fields := fairy.Col(providerField, versionField)
	if twoColumns {
		fields = fairy.Row(providerField.Basis(0).Grow(1), versionField.Basis(0).Grow(1))
	}
	fields.Gap(16).PadEdges(4, 14, 4, 30).BorderEdges(0, 0, 0, 1, t.Foreground.Alpha(0.2))

	label := T(prefix + "start_build")
	if f.task == "build-dll" {
		label = T(prefix + "building")
	}
	return fairy.Col(
		s.buildToolsPathField(running),
		s.gitSourceField(running),
		fields,
		kit.Button(label, s.run4001Build, kit.Ghost,
			kit.Disabled(running || f.importer == "" || f.versionsErr || len(f.versions) == 0)).AlignSelf(fairy.Start),
	).Gap(16)
}

func (s *Shell) fixer4001Diversify(running bool) *fairy.El {
	f := &s.tools.fixer4001
	t := kit.T()
	const prefix = "page.tools.4001_fixer."
	description, label, icon := T(prefix+"obfuscate_description"), T(prefix+"start_obfuscate"), (*svg.Vector)(nil)
	if f.backupPath != "" {
		description, label, icon = T(prefix+"restore_description"), T(prefix+"start_restore"), lucide.RotateCcw
	}
	switch f.task {
	case "restore-dll":
		label, icon = T(prefix+"restoring"), lucide.RotateCcw
	case "diversify-dll":
		label, icon = T(prefix+"obfuscating"), nil
	}
	opts := []kit.Option{kit.Ghost, kit.Disabled(running || f.importer == "")}
	if icon != nil {
		opts = append(opts, kit.Icon(icon))
	}
	action := s.run4001Diversify
	if f.backupPath != "" {
		action = s.run4001Restore
	}
	return fairy.Col(
		fairy.Text(description).FontSize(14).LineHeight(20).Color(t.MutedForeground).Wrap(),
		kit.Button(label, action, opts...).AlignSelf(fairy.Start),
	).Gap(16)
}

// fixer4001ProgressText translates a progress code that is a locale key or a known XXMI code.
func fixer4001ProgressText(code string) string {
	switch {
	case strings.HasPrefix(code, "page.tools."):
		return T(code)
	case strings.HasPrefix(code, "XXMI_"):
		if key := "page.tools.4001_fixer.progress." + code; catalog.Has(key) {
			return T(key)
		}
	}
	return code
}

func (s *Shell) fixer4001Status(running bool) *fairy.El {
	f := &s.tools.fixer4001
	if f.progress == "" {
		return nil
	}
	t := kit.T()
	text := fixer4001ProgressText(f.progress)
	failed := strings.Contains(f.progress, "ERR") || strings.Contains(f.progress, "Error")
	succeeded := strings.Contains(f.progress, "SUCCESS") || strings.Contains(f.progress, "ALREADY")
	ink := t.MutedForeground
	if failed {
		ink = t.Destructive
	}

	card := fairy.Col().Gap(6).FontSize(14).Color(ink)
	if running || failed || succeeded {
		status := kit.LatticeDone
		label := ""
		var color fairy.Color
		switch {
		case running:
			status = kit.LatticeWorking
			if strings.Contains(f.progress, "DOWNLOAD") {
				status = kit.LatticeDownloading
			}
			label = text
			color = t.MutedForeground
		case failed:
			status = kit.LatticeFailed
		}
		card.Child(kit.LatticeStatus(kit.LatticeStatusProps{
			ID:       "tools.4001.status",
			Status:   status,
			Label:    label,
			Grid:     4,
			Color:    color,
			Size:     16,
			FontSize: 14,
		}))
		if !running {
			card.Child(fairy.Text(text).Wrap())
		}
	} else {
		card.Child(fairy.Text(text).Medium().Wrap())
	}
	if f.backupPath != "" {
		card.Child(fairy.Text(T("page.tools.4001_fixer.backup_path", "path", f.backupPath)).FontSize(12).
			Weight(400).Color(t.MutedForeground).Wrap())
	}
	if f.errorMessage != "" {
		card.Child(
			fairy.Col(fairy.Text(f.errorMessage).Wrap()).MaxH(160).ScrollY().Pad(8).Radius(4).Border(1, t.Border).
				Fill(t.Muted.Alpha(0.4)).
				Font(monoFont).FontSize(12).Weight(400).Color(t.Destructive).MarginEdges(4, 0, 0, 0),
		)
	}
	return card.Key("tools.4001.status").Pad(12).Radius(6).Fill(t.Muted.Alpha(0.5)).
		Enter(fairy.Fade().With(motion.Bezier(0.15, 0.25, 0.1, 0.25, 1)))
}

func (s *Shell) buildToolsPathField(disabled bool) *fairy.El {
	b := &s.tools.fixer4001.buildTools
	t := kit.T()
	const prefix = "page.tools.4001_fixer."
	locked := b.saved != ""
	save := func() {
		candidate := strings.TrimSpace(b.draft)
		if disabled || locked || b.busy || candidate == "" {
			return
		}
		b.busy, b.err = true, ""
		s.background(func(ctx context.Context) {
			result, err := s.deps.Tools.FourThousandOneFixerSetBuildToolsPath(ctx, candidate)
			if err != nil {
				err = s.toolError(err, "4001-fixer.build-tools-path.save", map[string]any{"path": candidate})
			}
			fairy.Go(func() {
				b.busy = false
				switch {
				case err != nil:
					b.err = err.Error()
				case result.Found:
					b.saved, b.draft = result.Path, result.Path
				default:
					b.err = T(prefix + "build_tools_path_not_found")
				}
			})
		})
	}
	clearPath := func() {
		if disabled || !locked || b.busy {
			return
		}
		b.busy, b.err = true, ""
		s.background(func(ctx context.Context) {
			err := s.deps.Tools.FourThousandOneFixerClearBuildToolsPath(ctx)
			if err != nil {
				err = s.toolError(err, "4001-fixer.build-tools-path.clear", nil)
			}
			fairy.Go(func() {
				b.busy = false
				if err != nil {
					b.err = err.Error()
					return
				}
				b.saved, b.draft = "", ""
			})
		})
	}

	field := kit.TextField(b.draft, func(value string) { b.draft, b.err = value, "" },
		kit.Placeholder(T(prefix+"build_tools_path_placeholder")), kit.Label(T(prefix+"build_tools_path")),
		kit.Disabled(locked || disabled || b.busy)).Key("tools.4001.build-tools").Grow(1).MinW(0).Font(monoFont).
		OnSubmit(func(string) { save() })
	var action *fairy.El
	if locked {
		clearLabel := T(prefix + "build_tools_path_clear")
		action = kit.IconButton(lucide.X, clearPath, kit.Loading(b.busy),
			kit.Tooltip(clearLabel), kit.Disabled(disabled || b.busy)).Label(clearLabel)
	} else {
		action = kit.Button(T(prefix+"build_tools_path_save"), save, kit.Ghost, kit.Loading(b.busy),
			kit.Disabled(disabled || b.busy || strings.TrimSpace(b.draft) == ""))
	}
	hint := fairy.Text(T(prefix + "build_tools_path_hint")).FontSize(12).LineHeight(16).Color(t.MutedForeground).Wrap()
	if b.err != "" {
		hint = fairy.Text(b.err).FontSize(12).LineHeight(16).Color(t.Destructive).Wrap()
	}
	return fairy.Col(
		fixerLabel(T(prefix+"build_tools_path")),
		fairy.Row(field, action.Shrink(0)).Gap(8).Align(fairy.Center),
		hint,
	).Gap(8).PadEdges(4, 14, 4, 30).BorderEdges(0, 0, 0, 1, t.Foreground.Alpha(0.2))
}

func (s *Shell) gitSourceField(disabled bool) *fairy.El {
	g := &s.tools.fixer4001.git
	t := kit.T()
	const prefix = "page.tools.4001_fixer."

	// The build falls back to the bundled Git when PATH has none, so that is the choice shown.
	selected := g.source
	if g.loaded && !g.loadFailed && (selected == "" || (selected == fixer4001.GitSourceSystem && g.systemPath == "")) {
		selected = fixer4001.GitSourceBundled
	}
	items := []kit.Item{
		{Value: fixer4001.GitSourceSystem, Label: T(prefix + "git_source_system"), Disabled: g.systemPath == ""},
		{Value: fixer4001.GitSourceBundled, Label: T(prefix + "git_source_bundled")},
	}
	choose := func(source string) {
		if disabled || g.busy || source == selected {
			return
		}
		previous := g.source
		g.source, g.busy, g.err = source, true, ""
		s.background(func(ctx context.Context) {
			err := s.deps.Tools.FourThousandOneFixerSetGitSource(ctx, source)
			if err != nil {
				err = s.toolError(err, "4001-fixer.git-source.save", map[string]any{"source": source})
			}
			fairy.Go(func() {
				g.busy = false
				if err != nil {
					g.source, g.err = previous, err.Error()
				}
			})
		})
	}

	field := fairy.Col(
		fixerLabel(T(prefix+"git_source")),
		kit.Select("tools.4001.git-source", selected, items, choose, kit.Label(T(prefix+"git_source")),
			kit.Placeholder(T(prefix+"git_source")), kit.Disabled(disabled || !g.loaded || g.busy)).WFull().MaxW(320),
	).Gap(8).PadEdges(4, 14, 4, 30).BorderEdges(0, 0, 0, 1, t.Foreground.Alpha(0.2))
	switch {
	case g.err != "":
		field.Child(fairy.Text(g.err).FontSize(12).LineHeight(16).Color(t.Destructive).Wrap())
	case !g.loaded:
	case g.systemPath == "":
		field.Child(fairy.Text(T(prefix + "git_source_system_missing")).FontSize(12).LineHeight(16).
			Color(t.MutedForeground).Wrap())
	case selected == fixer4001.GitSourceSystem:
		field.Child(fairy.Text(g.systemPath).Font(monoFont).FontSize(12).LineHeight(16).
			Color(t.MutedForeground).Wrap())
	}
	return field
}

// begin4001 marks task as running, or shows the importer prompt when none is selected.
func (s *Shell) begin4001(task, progress string) bool {
	f := &s.tools.fixer4001
	if f.task != "" {
		return false
	}
	if f.importer == "" {
		f.progress, f.errorMessage = "page.tools.4001_fixer.select_importer_msg", ""
		return false
	}
	f.task, f.progress, f.errorMessage = task, progress, ""
	return true
}

func (s *Shell) run4001Build() {
	f := &s.tools.fixer4001
	if !s.begin4001("build-dll", "XXMI_INIT") {
		return
	}
	f.backupPath = ""
	importer := f.importer
	input := tools.Fixer4001BuildInput{
		Provider: f.provider, Version: f.version, ImporterKey: f.importerKey, ImporterPath: &importer,
	}
	s.background(func(ctx context.Context) {
		result := s.deps.Tools.FourThousandOneFixerBuildDll(ctx, input)
		fairy.Go(func() { s.finish4001(result, true) })
	})
}

func (s *Shell) run4001Diversify() {
	f := &s.tools.fixer4001
	if !s.begin4001("diversify-dll", "XXMI_OBFUSCATE_INIT") {
		return
	}
	f.backupPath = ""
	importer := f.importer
	input := tools.Fixer4001ImporterInput{ImporterKey: f.importerKey, ImporterPath: &importer}
	s.background(func(ctx context.Context) {
		result := s.deps.Tools.FourThousandOneFixerDiversifyDllPadding(ctx, input)
		fairy.Go(func() {
			if result.BackupPath != nil && *result.BackupPath != "" {
				f.backupPath = *result.BackupPath
			}
			s.finish4001(result, false)
		})
	})
}

func (s *Shell) run4001Restore() {
	if !s.begin4001("restore-dll", "XXMI_RESTORE_INIT") {
		return
	}
	importer := s.tools.fixer4001.importer
	s.background(func(ctx context.Context) {
		result := s.deps.Tools.FourThousandOneFixerRestoreDiversifiedDll(ctx,
			tools.Fixer4001PathInput{ImporterPath: &importer})
		fairy.Go(func() { s.finish4001(result, true) })
	})
}

// finish4001 applies a task's result. The progress events end a successful task; a failed one ends here and
// reads the importer's backup again, since a failed task may have left it in place. clearBackup drops the
// backup path a successful build or restore removed.
func (s *Shell) finish4001(result tools.Fixer4001Result, clearBackup bool) {
	f := &s.tools.fixer4001
	if !result.Success {
		f.errorMessage, f.task, f.checked = deref(result.ErrorMessage), "", ""
		return
	}
	if clearBackup {
		f.backupPath = ""
	}
}

func fixerLabel(text string) *fairy.El {
	return fairy.Text(strings.ToUpper(text)).
		FontSize(12).
		LineHeight(16).
		LetterSpacing(1.2).
		Medium().
		Color(kit.T().MutedForeground)
}

// fixerChip is a toggle button of a 4001 fixer choice row.
func fixerChip(label string, selected, disabled bool, onClick func()) *fairy.El {
	t := kit.T()
	chip := fairy.Text(label).Font(monoFont).FontSize(12).LineHeight(16).PadXY(12, 6).Radius(4).Role(fairy.RoleButton).
		Label(label).Selected(selected).Disabled(disabled).Animate(motion.Fast)
	if selected {
		chip.Fill(t.Accent).Color(t.AccentForeground).Border(1, t.Accent)
	} else {
		chip.Fill(t.Secondary).Color(t.SecondaryForeground).Border(1, t.Border).HoverBorder(t.Accent.Alpha(0.5))
	}
	if disabled {
		return chip.Opacity(0.5)
	}
	return chip.Cursor(fairy.CursorPointer).Focusable().OnClick(onClick)
}
