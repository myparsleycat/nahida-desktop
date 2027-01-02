package ui

import (
	"context"
	"errors"
	"strings"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/kit"

	"nahida.live/desktop/internal/compatibility"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/xxmi"
)

func (a *App) resumeCompatibility(ctx context.Context) {
	key, err := a.deps.XXMI.ResumeCompatibility(ctx)
	a.finishResume(ctx, key, err)
}

func (a *App) finishResume(ctx context.Context, key string, err error) {
	options := a.deps.XXMI.ResumeLaunchOptions()
	fairy.Go(func() {
		a.xxmiOperations.guard.resuming = false
		if ctx.Err() != nil || infra.IsCancellationError(err) {
			return
		}
		if a.main != nil {
			a.main.refreshXXMI()
		}
		if key == "" && err == nil {
			return
		}
		if a.main == nil && a.deps.ShowMain != nil {
			a.deps.ShowMain()
		}
		if err != nil {
			blocked, ok := errors.AsType[*xxmi.BlockedUpdate](err)
			if ok && a.showFileBlock(err, "resume-compatibility", "update", func() {
				a.xxmiOperations.guard.resuming = true
				a.backgroundXXMI(func(ctx context.Context) {
					key, err := a.deps.XXMI.RetryBlockedUpdate(ctx, blocked)
					a.finishResume(ctx, key, err)
				})
			}) {
				return
			}
			a.xxmiFail(err, "resume-compatibility", nil, "")
			if key == "" {
				return
			}
		}
		if !a.xxmiOperations.guard.starting[key] {
			a.launchWithEffects(
				ctx,
				launchRequest{
					importer:  key,
					options:   options,
					selection: a.modOperations.selection,
				},
			)
		}
	})
}

func (a *App) confirmCompatibility(ctx context.Context, plan xxmi.CompatibilityPlan) (xxmi.CompatibilityChoice, error) {
	var choice xxmi.CompatibilityChoice
	approved, err := a.confirmXXMI(ctx, func() Confirmation {
		const prefix = "page.setting.xxmi.builtin.compatibility."
		description := T(prefix + "description")
		confirmLabel := T("g.apply")
		if plan.Restart {
			description = T(prefix + "restart")
			confirmLabel = T(prefix + "applyAndRestart")
		}
		return Confirmation{
			key:   "ui.compatibility",
			Title: T(prefix + "title"), Description: description, Width: 512,
			Body: func() *fairy.El {
				return compatibilityChoices(plan, &choice)
			},
			ConfirmLabel: confirmLabel,
		}
	})
	if err != nil {
		return xxmi.CompatibilityChoice{}, err
	}
	choice.Approved = approved
	return choice, nil
}

func (a *App) confirmXXMI(ctx context.Context, build func() Confirmation) (bool, error) {
	var shell *Shell
	var id int
	result := make(chan bool, 1)
	fairy.Do(func() {
		if ctx.Err() != nil || a.ctx.Err() != nil {
			return
		}
		shell = a.main
		if a.deps.ShowMain != nil {
			shell = a.deps.ShowMain()
		}
		if shell == nil {
			return
		}
		c := build()
		c.OnResult = func(approved bool) { result <- approved }
		id = shell.confirms.compatibility.enqueue(c)
	})
	if shell == nil {
		return false, context.Canceled
	}
	select {
	case approved := <-result:
		return approved, ctx.Err()
	case <-shell.ctx.Done():
		return false, context.Canceled
	case <-a.ctx.Done():
		return false, context.Canceled
	case <-ctx.Done():
		fairy.Go(func() { shell.confirms.compatibility.remove(id) })
		return false, ctx.Err()
	}
}

func compatibilityChoices(plan xxmi.CompatibilityPlan, choice *xxmi.CompatibilityChoice) *fairy.El {
	const prefix = "page.setting.xxmi.builtin."
	t := kit.T()
	body := fairy.Col().Gap(10).MaxH(384).ScrollY()
	if len(plan.CustomGames) > 0 {
		body.Child(toggleRow(T(prefix+"compatibility.replaceCustom"),
			T(prefix+"compatibility.customDescription", "games", strings.Join(plan.CustomGames, ", ")),
			choice.ReplaceCustom, func(on bool) { choice.ReplaceCustom = on }, false))
	}
	if len(plan.SharedGames) > 0 {
		body.Child(toggleRow(T(prefix+"compatibility.shared"),
			T(prefix+"compatibility.sharedDescription", "games", strings.Join(plan.SharedGames, ", ")),
			choice.Shared, func(on bool) { choice.Shared = on }, false))
	}
	for _, change := range plan.Changes {
		component, _ := xxmi.SplitImporterPackageID(change.Component)
		switch component {
		case compatibility.Desktop:
			component = "Nahida Desktop"
		case compatibility.DLL:
			component = T(prefix + "libs")
			if change.Importer != "" {
				component = change.Importer + " · " + component
			}
		default:
			component = strings.TrimPrefix(component, "importer:")
		}
		if change.Source != "" {
			component += " · " + change.Source
		}
		version := change.To
		if version == "" {
			version = change.From
		} else if change.From != "" && change.From != change.To {
			version = change.From + " → " + version
		}
		item := fairy.Col(fairy.Text(component).Medium().Wrap()).Gap(4).FontSize(14).LineHeight(20)
		if version != "" {
			item.Child(fairy.Text(version).Font(monoFont).FontSize(12).Wrap())
		}
		if change.Reason != "" {
			item.Child(fairy.Text(T(prefix + "compatibility.reason." + change.Reason)).Color(t.MutedForeground).Wrap())
		}
		body.Child(item.Pad(12).Radius(8).Fill(t.Muted.Alpha(0.5)))
	}
	return body
}
