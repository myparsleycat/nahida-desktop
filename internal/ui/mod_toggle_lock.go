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
	"github.com/myparsleycat/fairy/svg"

	"nahida.live/desktop/internal/gamelink"
	"nahida.live/desktop/internal/mod"
	"nahida.live/desktop/internal/platform"
)

const (
	modToggleLockText    = "page.mod.toggle-lock."
	toggleMenuWidth      = 240
	togglePreviewMinSize = 80
)

func toggleMenuPreviewSize(windowWidth float32) float32 {
	// Keep room on at least one side for Fairy's menu gap, panel padding and window margin.
	const gap, padding, margin = 4, 4, 4
	return min(toggleMenuWidth, (windowWidth-toggleMenuWidth)/2-gap-2*padding-margin)
}

func toggleLockPreview(windowWidth float32, reason string) func() *fairy.El {
	width := toggleMenuPreviewSize(windowWidth)
	if width < togglePreviewMinSize {
		return nil
	}
	return func() *fairy.El { return fairy.Text(T(modToggleLockText + reason)).W(width).Wrap().Pad(8) }
}

type modToggleLockSession struct {
	target  mod.ToggleLockTarget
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

	s.backgroundRead(func(ctx context.Context) {
		targets := s.deps.Mod.ToggleLockTargets(root)
		if len(targets) == 0 {
			paths, err := s.deps.Mod.SavedToggleLocks(ctx, root)
			if err != nil {
				s.modError(err, "load-saved-toggle-locks", map[string]any{"root": root})
			}
			targets = []mod.ToggleLockTarget{{Directory: ".", Locks: &gamelink.ToggleLockSnapshot{
				Directories: paths, Failed: err != nil,
			}}}
		}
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
					m.toggleLockSessions[index].target = target
					sessions = append(sessions, m.toggleLockSessions[index])
				} else {
					sessions = append(sessions, &modToggleLockSession{target: target})
				}
			}
			m.toggleLockSessions = sessions
		})
	})
}

func (s *Shell) loadModToggleLocks(session *modToggleLockSession) {
	if session.pending {
		return
	}
	if session.target.Session == (gamelink.SessionID{}) {
		s.refreshModToggleLocks()
		return
	}
	session.pending = true
	id := session.target.Session
	s.backgroundRead(func(ctx context.Context) {
		_, err := s.deps.Mod.GetToggleLocks(ctx, id)
		fairy.Go(func() {
			if !slices.Contains(s.mods.toggleLockSessions, session) {
				return
			}
			session.pending = false
			if err != nil {
				s.modError(err, "get-toggle-locks", map[string]any{"pid": session.target.Session.PID})
			}
		})
	})
}

func (session *modToggleLockSession) icon(directory string) *svg.Vector {
	snapshot := session.target.Locks
	if snapshot == nil || snapshot.Failed && snapshot.ReceiveSequence == 0 {
		return lucide.RefreshCw
	}
	icon := lucide.LockOpen
	for _, locked := range snapshot.Directories {
		if platform.SameOrChildPath(locked, directory) {
			return lucide.Lock
		}
		if platform.SameOrChildPath(directory, locked) {
			icon = lucide.FolderLock
		}
	}
	return icon
}

func (s *Shell) modToggleLockIcon(path string) *svg.Vector {
	m := &s.mods
	if len(m.toggleLockSessions) == 0 {
		return lucide.LockOpen
	}
	relative, err := filepath.Rel(m.toggleLockRoot, path)
	if err != nil || relative == "." || !filepath.IsLocal(relative) {
		return lucide.LockOpen
	}
	icon := lucide.LockOpen
	for _, session := range m.toggleLockSessions {
		switch session.icon(filepath.Join(session.target.Directory, relative)) {
		case lucide.Lock:
			return lucide.Lock
		case lucide.FolderLock:
			icon = lucide.FolderLock
		}
	}
	return icon
}

func (s *Shell) modToggleLockButton(info mod.ModInfo) *fairy.El {
	item := s.modToggleLockMenuItem(info)
	label := item.Label
	if item.Loading {
		label = T(modToggleLockText + "loading")
	} else if item.Checkbox || len(item.Submenu) > 0 {
		switch item.Icon {
		case lucide.Lock:
			label = T(modToggleLockText + "active")
		case lucide.FolderLock:
			label = T(modToggleLockText + "partial")
		}
	}
	button := kit.IconButton(item.Icon, item.OnClick, kit.Small, kit.Disabled(item.Disabled),
		kit.Loading(item.Loading), kit.Tooltip(label)).Label(label)
	if !item.Disabled && len(item.Submenu) > 0 {
		return kit.DropdownMenu(
			"mod.toggle-lock:"+info.Path,
			button,
			item.Submenu,
			kit.MaxWidth(toggleMenuWidth),
			kit.AlignEnd,
		)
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
		return kit.MenuItem{
			Label: title, Icon: s.modToggleLockIcon(info.Path), Submenu: items,
			SubmenuWidth: toggleLockSubmenuWidth(m.windowWidth),
		}
	}
	reason := "connection-required"
	if !info.IsEnabled {
		reason = "mod-disabled"
	} else if m.toggleLockSearching {
		reason = "loading"
	}
	return kit.MenuItem{
		Label: title, Icon: lucide.LockOpen, Checkbox: true, Disabled: true, Loading: m.toggleLockSearching,
		Preview: toggleLockPreview(m.windowWidth, reason),
	}
}

func toggleLockSubmenuWidth(windowWidth float32) float32 {
	// Leave room beside the parent, which can be either the context menu or the session list.
	return min(toggleMenuWidth, max(144, (windowWidth-toggleMenuWidth)/2-8))
}

func (s *Shell) modToggleLockSessionItem(
	info mod.ModInfo, session *modToggleLockSession, relative, label string,
) kit.MenuItem {
	directory := filepath.Join(session.target.Directory, relative)
	item := kit.MenuItem{
		Label: label, Icon: session.icon(directory), Disabled: session.pending, Loading: session.pending,
	}
	snapshot := session.target.Locks
	if snapshot == nil || snapshot.Failed {
		if snapshot == nil || session.pending {
			item.Disabled, item.Loading = true, true
			item.Preview = toggleLockPreview(s.mods.windowWidth, "loading")
		} else {
			item.Label = T(modToggleLockText+"retry", "label", label)
			item.OnClick = func() { s.loadModToggleLocks(session) }
		}
		return item
	}

	if item.Icon != lucide.LockOpen {
		for _, locked := range snapshot.Directories {
			if platform.SamePathFold(locked, directory) {
				item.Checked = true
			} else if !platform.SameOrChildPath(locked, directory) && !platform.SameOrChildPath(directory, locked) {
				continue
			}
			item.Submenu = append(item.Submenu, kit.MenuItem{
				Label: locked, Icon: lucide.Lock, Checkbox: true, Checked: true,
				Preview: toggleLockPreview(s.mods.windowWidth, "unlock-folder"),
				OnClick: func() { s.setModToggleLock(info.Path, session, locked, false) },
			})
		}
		if item.Icon == lucide.FolderLock {
			item.Submenu = append(item.Submenu, kit.MenuItem{
				Label: T(modToggleLockText + "lock-all"), Icon: lucide.Lock, Disabled: !info.IsEnabled,
				OnClick: func() { s.setModToggleLock(info.Path, session, "", true) },
			})
		}
		if !item.Checked || len(item.Submenu) > 1 {
			item.Checked = false
			item.SubmenuWidth = toggleLockSubmenuWidth(s.mods.windowWidth)
			return item
		}
		item.Submenu = nil
	}
	item.Checkbox = true
	description := "description"
	if !info.IsEnabled && !item.Checked {
		item.Disabled = true
		description = "mod-disabled"
	}
	item.Preview = toggleLockPreview(s.mods.windowWidth, description)
	locked := item.Checked
	if !item.Disabled {
		item.OnClick = func() { s.setModToggleLock(info.Path, session, "", !locked) }
	}
	return item
}

func (s *Shell) setModToggleLock(path string, session *modToggleLockSession, directory string, locked bool) {
	if session.target.Locks == nil || session.target.Locks.Failed || session.pending ||
		!slices.Contains(s.mods.toggleLockSessions, session) {
		return
	}
	session.pending = true
	id := session.target.Session
	s.background(func(ctx context.Context) {
		_, err := s.deps.Mod.SetToggleLock(ctx, id, path, directory, locked)
		fairy.Go(func() {
			session.pending = false
			s.refreshModToggleLocks()
			if err != nil {
				s.modError(err, "set-toggle-lock", map[string]any{"path": path, "pid": session.target.Session.PID})
				label := modToggleLockText + "save-failed"
				if errors.Is(err, mod.ErrToggleLockNotConfirmed) {
					label = modToggleLockText + "unconfirmed"
				}
				s.toasts.Show(kit.ToastError, T(label), "")
			}
		})
	})
}
