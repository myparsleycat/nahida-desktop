package app

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/url"
	"time"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/webview"

	"nahida.live/desktop/internal/platform"
	"nahida.live/desktop/internal/ui"
)

func (opts loginWindowOptions) verifyTurnstile(ctx context.Context, language string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()

	type result struct {
		token string
		err   error
	}
	done := make(chan result, 1)
	fairy.Go(func() {
		if ctx.Err() != nil {
			return
		}

		dark := opts.Dark()
		theme := "light"
		if dark {
			theme = "dark"
		}
		query := url.Values{"theme": {theme}, "lang": {language}}
		state := rand.Text()
		page := (&url.URL{
			Scheme: "https", Host: "nahida.live", Path: "/desktop/turnstile",
			RawQuery: query.Encode(), Fragment: state,
		}).String()

		var window *fairy.Window
		var view *webview.WebView
		outcome := result{err: context.Canceled}
		finish := func(token string, err error) {
			if window == nil {
				return
			}
			outcome = result{token, err}
			window.Close()
			window = nil
		}

		var loading *time.Timer
		view = webview.New(webview.Options{
			URL: page, UserDataFolder: opts.UserDataFolder, BrowserArgs: opts.BrowserArgs,
			OnError: func(err error) { finish("", err) },
			OnNavigated: func(location string, ok bool) {
				if !ok || location != page {
					finish("", errors.New("could not load the Turnstile page"))
				}
			},
			OnMessage: func(raw string) {
				var message struct {
					State string `json:"state"`
					Type  string `json:"type"`
					Token string `json:"token"`
				}
				if window == nil || view.URL() != page || json.Unmarshal([]byte(raw), &message) != nil ||
					message.State != state {
					return
				}
				if message.Type == "ready" {
					loading.Stop()
					return
				}
				if message.Type != "success" || message.Token == "" || len(message.Token) > 2048 {
					finish("", errors.New("failed Turnstile challenge"))
					return
				}
				finish(message.Token, nil)
			},
		})

		var err error
		window, err = fairy.NewWindow(fairy.Options{
			Title: ui.T("page.drive.import.verify"), Icon: opts.Icon, Dark: dark, Font: opts.Font,
			Width: 400, Height: 380, MinWidth: 352, MinHeight: 360,
			View: func(*fairy.Cx) *fairy.El { return webview.Host(view).WFull().HFull() },
		})
		if err != nil {
			view.Close()
			done <- result{err: err}
			return
		}

		loading = time.AfterFunc(30*time.Second, func() {
			fairy.Go(func() { finish("", errors.New("timed out loading the Turnstile widget")) })
		})
		stop := context.AfterFunc(ctx, func() { fairy.Go(func() { finish("", ctx.Err()) }) })
		window.SetOnDestroy(func() {
			window = nil
			stop()
			loading.Stop()
			view.Close()
			done <- outcome
		})
		window.Show()
		platform.ForceForegroundWindow(window.HWND())
	})
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case r := <-done:
		return r.token, r.err
	}
}
