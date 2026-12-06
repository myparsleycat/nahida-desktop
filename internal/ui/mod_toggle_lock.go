package ui

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/icons/lucide"
	"github.com/myparsleycat/fairy/kit"

	"nahida.live/desktop/internal/gamelink"
	"nahida.live/desktop/internal/mod"
	"nahida.live/desktop/internal/platform"
)

const modToggleLockText = "page.mod.toggle-lock."

type modToggleLockSession struct {
	target  mod.ToggleLockTarget
	locked  []string
	ready   bool
	pending bool
}

func (s *Shell) refreshModToggleLocks() {
	m := &s.mods
	var root string
	if game := s.gameConfig(); game != nil && !s.isNteGame() {
		root = game.ModFolderPath
	}
	if !platform.SamePathFold(root, m.toggleLockRoot) {
		m.toggleLockRoot = root
		m.toggleLockSessions = nil
	}
	m.toggleLockSeq++
	seq := m.toggleLockSeq
	m.toggleLockSearching = root != "" && len(m.toggleLockSessions) == 0
	if root == "" {
		return
	}

	s.backgroundRead(func(context.Context) {
		targets := s.deps.Mod.ToggleLockTargets(root)
		fairy.Go(func() {
			if seq != m.toggleLockSeq {
				return
			}
			m.toggleLockSearching = false
			sessions := make([]*modToggleLockSession, 0, len(targets))
			for _, target := range targets {
				index := slices.IndexFunc(m.toggleLockSessions, func(session *modToggleLockSession) bool {
					return session.target.Session == target.Session &&
						platform.SamePathFold(session.target.Directory, target.Directory)
				})
				if index >= 0 {
					sessions = append(sessions, m.toggleLockSessions[index])
				} else {
					session := &modToggleLockSession{target: target}
					sessions = append(sessions, session)
					s.loadModToggleLocks(session)
				}
			}
			m.toggleLockSessions = sessions
		})
	})
}

func (s *Shell) loadModToggleLocks(session *modToggleLockSession) {
	if session.ready || session.pending {
		return
	}
	session.pending = true
	s.backgroundRead(func(ctx context.Context) {
		locked, err := s.deps.Mod.GetToggleLocks(ctx, session.target.Session)
		fairy.Go(func() {
			if !slices.Contains(s.mods.toggleLockSessions, session) {
				return
			}
			session.pending = false
			if err != nil {
				s.modError(err, "get-toggle-locks", map[string]any{"pid": session.target.Session.PID})
				return
			}
			session.locked, session.ready = locked, true
		})
	})
}

func (session *modToggleLockSession) isLocked(directory string) bool {
	return session.ready && slices.ContainsFunc(session.locked, func(locked string) bool {
		return platform.SameOrChildPath(locked, directory)
	})
}

func (s *Shell) modToggleLocked(path string) bool {
	m := &s.mods
	if len(m.toggleLockSessions) == 0 {
		return false
	}
	relative, err := filepath.Rel(m.toggleLockRoot, path)
	if err != nil || relative == "." || !filepath.IsLocal(relative) {
		return false
	}
	return slices.ContainsFunc(m.toggleLockSessions, func(session *modToggleLockSession) bool {
		return session.isLocked(filepath.Join(session.target.Directory, relative))
	})
}

func (s *Shell) modToggleLockButton(info mod.ModInfo) *fairy.El {
	item := s.modToggleLockMenuItem(info)
	label := item.Label
	switch {
	case item.Loading:
		label = T(modToggleLockText + "loading")
	case item.Icon == lucide.Lock:
		label = T(modToggleLockText + "active")
	}
	button := kit.IconButton(item.Icon, item.OnClick, kit.Small, kit.Disabled(item.Disabled),
		kit.Loading(item.Loading), kit.Tooltip(label)).Label(label)
	if !item.Disabled && len(item.Submenu) > 0 {
		return kit.DropdownMenu("mod.toggle-lock:"+info.Path, button, item.Submenu, kit.MaxWidth(240), kit.AlignEnd)
	}
	if item.Checkbox {
		button.Checked(item.Checked)
	}
	return button
}

func (s *Shell) modToggleLockMenuItem(info mod.ModInfo) kit.MenuItem {
	m := &s.mods
	title := T(modToggleLockText + "menu")
	relative, err := filepath.Rel(m.toggleLockRoot, info.Path)
	if err == nil && relative != "." && filepath.IsLocal(relative) && len(m.toggleLockSessions) > 0 {
		items := make([]kit.MenuItem, 0, len(m.toggleLockSessions))
		for _, session := range m.toggleLockSessions {
			label := title
			if len(m.toggleLockSessions) > 1 {
				label = fmt.Sprintf("%s (PID %d)", session.target.Game, session.target.Session.PID)
			}
			items = append(items, s.modToggleLockSessionItem(info, session, relative, label))
		}
		if len(items) == 1 {
			return items[0]
		}
		icon := lucide.LockOpen
		if s.modToggleLocked(info.Path) {
			icon = lucide.Lock
		}
		return kit.MenuItem{Label: title, Icon: icon, Submenu: items}
	}
	reason := "connection-required"
	if !info.IsEnabled {
		reason = "mod-disabled"
	} else if m.toggleLockSearching {
		reason = "loading"
	}
	return kit.MenuItem{
		Label: title, Icon: lucide.LockOpen, Checkbox: true, Disabled: true, Loading: m.toggleLockSearching,
		Preview: func() *fairy.El { return fairy.Text(T(modToggleLockText + reason)).W(240).Pad(8) },
	}
}

func (s *Shell) modToggleLockSessionItem(
	info mod.ModInfo, session *modToggleLockSession, relative, label string,
) kit.MenuItem {
	item := kit.MenuItem{
		Label: label, Icon: lucide.LockOpen, Checkbox: true, Disabled: session.pending, Loading: session.pending,
	}
	if !session.ready {
		if session.pending {
			item.Preview = func() *fairy.El { return fairy.Text(T(modToggleLockText + "loading")).W(240).Pad(8) }
		} else {
			item.Label = T(modToggleLockText+"retry", "label", label)
			item.Checkbox = false
			item.OnClick = func() { s.loadModToggleLocks(session) }
		}
		return item
	}

	directory := filepath.Join(session.target.Directory, relative)
	var lockItems []kit.MenuItem
	var inherited bool
	for _, locked := range session.locked {
		if platform.SamePathFold(locked, directory) {
			item.Checked = true
			item.Icon = lucide.Lock
		} else if platform.SameOrChildPath(locked, directory) {
			inherited = true
		} else {
			continue
		}
		lockItems = append(lockItems, kit.MenuItem{
			Label: locked, Icon: lucide.Lock, Checkbox: true, Checked: true,
			Preview: func() *fairy.El { return fairy.Text(T(modToggleLockText + "unlock-folder")).W(240).Pad(8) },
			OnClick: func() { s.setModToggleLock(info.Path, session, locked, false) },
		})
	}
	if inherited {
		return kit.MenuItem{
			Label: label, Icon: lucide.Lock, Submenu: lockItems, Disabled: session.pending, Loading: session.pending,
		}
	}
	description := "description"
	if !info.IsEnabled && !item.Checked {
		item.Disabled = true
		description = "mod-disabled"
	}
	item.Preview = func() *fairy.El { return fairy.Text(T(modToggleLockText + description)).W(240).Pad(8) }
	locked := item.Checked
	if !item.Disabled {
		item.OnClick = func() { s.setModToggleLock(info.Path, session, "", !locked) }
	}
	return item
}

func (s *Shell) setModToggleLock(path string, session *modToggleLockSession, directory string, locked bool) {
	if !session.ready || session.pending || !slices.Contains(s.mods.toggleLockSessions, session) {
		return
	}
	session.pending = true
	s.backgroundRead(func(ctx context.Context) {
		applied, err := s.deps.Mod.SetToggleLock(ctx, session.target.Session, path, directory, locked)
		fairy.Go(func() {
			if !slices.Contains(s.mods.toggleLockSessions, session) {
				return
			}
			session.pending = false
			if err != nil {
				s.modError(err, "set-toggle-lock", map[string]any{"path": path, "pid": session.target.Session.PID})
				s.toasts.Show(kit.ToastError, T(modToggleLockText+"save-failed"), "")
				session.ready = false
				if !errors.Is(err, gamelink.ErrNotConnected) {
					s.loadModToggleLocks(session)
				}
				return
			}
			session.locked = slices.DeleteFunc(session.locked, func(directory string) bool {
				return platform.SamePathFold(directory, applied.Directory)
			})
			if applied.Locked {
				session.locked = append(session.locked, applied.Directory)
			}
		})
	})
}
