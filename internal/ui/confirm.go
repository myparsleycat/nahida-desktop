package ui

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/kit"

	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
)

// Confirmation is a modal question with a confirm and a cancel button, laid out as the React AlertDialog every
// confirmation used.
type Confirmation struct {
	DismissOnly bool
	Title       string
	Description string
	// Body, when set, builds content under the description on every frame the dialog shows.
	Body func() *fairy.El
	// ConfirmLabel and CancelLabel default to the common Confirm and Cancel texts.
	ConfirmLabel string
	CancelLabel  string
	// Danger styles the confirm button as destructive.
	Danger bool
	// Width defaults to 384.
	Width float32
	// OnResult runs on the UI thread with false when the dialog is cancelled or dismissed.
	OnResult func(confirmed bool)
	// Run, when set, runs on a background goroutine after the confirm button while the dialog stays open with a
	// busy confirm button. Success and cancellation close the dialog. Other errors stay in the dialog under
	// Failed, or the error's text when Failed is empty. OnResult(true) runs only after a success.
	Run    func() error
	Failed string

	id      int
	key     string
	running bool
	err     error
}

// confirmQueue holds the confirmations of one window, shown one at a time. Its state belongs to the UI thread.
type confirmQueue struct {
	items []Confirmation
	seq   int
}

// push shows c after the confirmations already queued. It may be called from any goroutine.
func (q *confirmQueue) push(c Confirmation) {
	fairy.Go(func() { q.enqueue(c) })
}

func (q *confirmQueue) enqueue(c Confirmation) int {
	q.seq++
	c.id = q.seq
	q.items = append(q.items, c)
	return c.id
}

func (q *confirmQueue) remove(id int) {
	q.items = slices.DeleteFunc(q.items, func(c Confirmation) bool { return c.id == id })
}

// A Desktop update can request approval while its own confirmation is still running.
type shellConfirmations struct {
	confirmQueue
	compatibility confirmQueue
}

func (q *shellConfirmations) len() int { return len(q.items) + len(q.compatibility.items) }

func (q *shellConfirmations) active() *confirmQueue {
	if len(q.compatibility.items) != 0 {
		return &q.compatibility
	}
	return &q.confirmQueue
}

// Confirm shows c in the main window after the confirmations already queued. It may be called from any
// goroutine.
func (s *Shell) Confirm(c Confirmation) { s.confirms.push(c) }

func (q *confirmQueue) show(cx *fairy.Cx) {
	if len(q.items) == 0 {
		return
	}
	c := q.items[0]
	// A second click that lands before the dialog leaves must not answer the next confirmation.
	answer := func(confirmed bool) {
		if len(q.items) == 0 || q.items[0].id != c.id || q.items[0].running {
			return
		}
		if confirmed && c.Run != nil {
			q.run(c)
			return
		}
		q.items = q.items[1:]
		if c.OnResult != nil {
			c.OnResult(confirmed)
		}
	}
	confirmLabel, cancelLabel := c.ConfirmLabel, c.CancelLabel
	if confirmLabel == "" {
		confirmLabel = T("g.confirm")
	}
	if cancelLabel == "" {
		cancelLabel = T("g.cancel")
	}
	variant := kit.Default
	if c.Danger {
		variant = kit.Destructive
	}
	width := c.Width
	if width == 0 {
		width = 384
	}
	var body *fairy.El
	if c.Body != nil {
		body = c.Body()
	}
	if c.err != nil {
		failed := c.Failed
		if failed == "" {
			failed = c.err.Error()
		}
		body = fairy.Col().
			Child(body, fairy.Text(failed).FontSize(14).LineHeight(20).Color(kit.T().Destructive)).
			Gap(16)
	}
	actions := []*fairy.El{kit.Button(cancelLabel, func() { answer(false) }, kit.Ghost, kit.Disabled(c.running))}
	if !c.DismissOnly {
		actions = append(actions, kit.Button(confirmLabel, func() { answer(true) }, variant, kit.Loading(c.running)))
	}
	kit.ShowDialog(cx, kit.DialogProps{
		Title:       c.Title,
		Description: c.Description,
		Body:        body,
		Width:       width,
		Actions:     actions,
		OnClose:     func() { answer(false) },
		Alert:       true,
		Key:         cmp.Or(c.key, "ui.confirm"),
	})
}

func (q *confirmQueue) run(c Confirmation) {
	q.items[0].running, q.items[0].err = true, nil
	go func() {
		err := c.Run()
		fairy.Go(func() {
			i := slices.IndexFunc(q.items, func(item Confirmation) bool { return item.id == c.id })
			if i < 0 {
				return
			}
			q.items[i].running = false
			if err != nil && !infra.IsCancellationError(err) {
				q.items[i].err = err
				return
			}
			q.items = slices.Delete(q.items, i, i+1)
			if c.OnResult != nil {
				c.OnResult(err == nil)
			}
		})
	}()
}

// promptUpdate asks to restart into the downloaded update. Later dismisses the prompt on the backend, so it
// is not offered again for this download.
func (s *Shell) promptUpdate() {
	if s.updateOffered {
		return
	}
	s.updateOffered = true
	description := T("updater.toast.available.description")
	if version := s.updater.ReleaseVersion; version != nil {
		description += "\n(" + platform.AppVersion + " → " + strings.TrimPrefix(*version, "v") + ")"
	}
	showOriginal := false
	s.Confirm(Confirmation{
		Title:        T("updater.toast.available.title"),
		Description:  description,
		Width:        576,
		Body:         func() *fairy.El { return s.releaseNotes(&showOriginal) },
		ConfirmLabel: T("updater.toast.available.action"),
		CancelLabel:  T("g.later"),
		// The dialog stays open while the swap helper starts, so a failed install can be retried or dismissed.
		Run: func() error {
			err := s.deps.Updater.InstallUpdate(context.Background())
			if err == nil || infra.IsCancellationError(err) {
				return err
			}
			return infra.ReportError(s.deps.Log, err, "Updater.InstallUpdate", infra.Diagnostic{
				Operation: "updater.install", Stage: "shell",
			})
		},
		OnResult: func(confirmed bool) {
			if !confirmed {
				s.updateOffered, s.updateDismissing = false, true
				go s.deps.Updater.DismissUpdateDialog()
			}
		},
	})
}

func (s *Shell) releaseNotes(showOriginal *bool) *fairy.El {
	notes := s.updater.ReleaseNotes
	if notes == nil {
		return nil
	}
	t := kit.T()
	original, translated := deref(notes.Original), deref(notes.Translated)
	text := translated
	if text == "" || *showOriginal {
		text = original
	}
	if text == "" {
		return nil
	}
	head := fairy.Row(fairy.Text(T("updater.toast.available.releaseNotesTitle")).FontSize(14).LineHeight(20).
		Medium().Grow(1)).Gap(12).Align(fairy.Center)
	if original != "" && translated != "" {
		label := T("updater.toast.available.showOriginal")
		if *showOriginal {
			label = T("updater.toast.available.showTranslation")
		}
		head.Child(kit.Button(label, func() { *showOriginal = !*showOriginal }, kit.Ghost, kit.Small))
	}
	return fairy.Col(
		head,
		fairy.Col(s.releaseNotesContent(text)).H(256).ScrollY().PadXY(12, 10).
			Radius(t.RadiusMd()).Fill(t.Muted.Alpha(0.5)),
	).Gap(8)
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func (s *Shell) downloadUpdate() {
	if s.updateBusy {
		return
	}
	s.updateBusy = true
	go func() {
		err := s.deps.Updater.DownloadUpdate(context.Background())
		if err != nil && !infra.IsCancellationError(err) {
			err = infra.ReportError(s.deps.Log, err, "Updater.DownloadUpdate", infra.Diagnostic{
				Operation: "updater.download", Stage: "shell",
			})
			s.toasts.Show(kit.ToastError, T("updater.titlebar.downloadAction"), err.Error())
		}
		fairy.Go(func() { s.updateBusy = false })
	}()
}
