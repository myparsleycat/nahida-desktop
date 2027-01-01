# In-game overlay

Manage mods and apply presets while playing. The overlay requires a Direct3D 11 game launched through the [built-in launcher](/others/set-up-xxmi) with the Nahida 3DMigoto build.

## Open the panel

1. Under [Settings → General](/features/settings#general) → `In-game overlay`, enable `Mod manager`. It is off by default.
2. Focus the game and press `Ctrl+Shift+F12`. If another application uses this shortcut, change it in the overlay settings.
3. Change a mod and press the shortcut again to close the panel. By default, closing the panel reloads mods if you made changes. For manual control, turn off reloading on close and press `F10` in the game.

## Toggle lock and notices

Enable `Toggle lock` on an active mod to block its in-game toggle inputs. Desktop saves locks for managed mods and reapplies them when it connects after a game restart. To allow input again, unlock the mod in the overlay or the mod manager.

In-game notices work independently of the panel and are on by default. They report reloads, downloads, and blocked toggle inputs. Enable toggle change notices to see the new value when using a game shortcut.

If only notices appear, check that `Mod manager` is enabled. If neither appears, check the launcher, library build, and graphics API.
