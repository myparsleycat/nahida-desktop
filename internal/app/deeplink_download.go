package app

import (
	"context"
	"errors"

	"github.com/myparsleycat/fairy"

	"nahida.live/desktop/internal/drive"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/ui"
)

// dispatchDeepLinkDownload starts a nahida://download request found in args.
// The download waits on startup and on the path selector, so it runs off the
// launch goroutine.
func (rt *runtime) dispatchDeepLinkDownload(args []string) {
	download := nahidaDeepLinkDownload(args)
	if download == nil {
		return
	}
	// Shutdown cancels the startup context, releasing a pending path selector.
	go rt.runDeepLinkDownload(rt.startup.ctx, *download)
}

func (rt *runtime) runDeepLinkDownload(ctx context.Context, download deepLinkDownload) {
	status, err := rt.startDeepLinkDownload(ctx, download)
	switch {
	case err != nil && ctx.Err() != nil:
		return
	case err != nil:
		_ = infra.ReportError(rt.log, err, "DeepLink:download", infra.Diagnostic{
			Severity:  infra.DiagnosticError,
			Operation: "deep-link-download",
			Fields:    map[string]any{"kind": download.Kind, "id": download.ID, "name": download.Name},
		})
		var redemptionErr *drive.ModTicketRedemptionError
		if errors.As(err, &redemptionErr) {
			rt.emit("fn:toast", platform.Toast{
				Title: ui.T("deeplink.download.ticket_unavailable_title"),
				Body:  ui.T("deeplink.download.ticket_unavailable_body"),
			})
			return
		}
		rt.emit("fn:toast", platform.Toast{Title: ui.T("deeplink.download.start_failed"), Body: download.Name})
	case status == "unauthorized":
		fairy.Go(func() {
			if shell := rt.window.show(); shell != nil {
				shell.NavigatePath(string(ui.RouteAuth))
				rt.emit(
					"fn:toast",
					platform.Toast{Title: ui.T("deeplink.download.login_required"), Body: download.Name},
				)
			}
		})
	case status == "canceled":
		rt.emit("fn:toast", platform.Toast{Title: ui.T("deeplink.download.canceled"), Body: download.Name})
	}
}

func (rt *runtime) startDeepLinkDownload(ctx context.Context, download deepLinkDownload) (string, error) {
	if err := rt.startup.wait(ctx); err != nil {
		return "", err
	}
	if download.Mod != nil && download.Mod.Token == "" && download.Mod.Sig == "" {
		return "", errors.New("mod download requires a token or signature")
	}
	// Shared links and mods carry their own credentials; only the user's own
	// drive needs a session.
	if download.Link == nil && download.Mod == nil && download.Ticket == "" {
		loggedIn, err := rt.auth.IsLoggedIn(ctx)
		if err != nil {
			return "", err
		}
		if !loggedIn {
			return "unauthorized", nil
		}
	}

	name := download.Name
	if name == "" && download.Ticket == "" {
		name = "item"
	}
	result, err := rt.drive.StartDownload(ctx, drive.StartDownloadParams{
		Items:     []drive.DownloadItem{{ID: download.ID, IsDir: download.IsDir, Name: name}},
		Link:      download.Link,
		Mod:       download.Mod,
		ModTicket: download.Ticket,
	})
	if err != nil {
		return "", err
	}
	return result.Status, nil
}
