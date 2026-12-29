# Mod Tools

Mod tools work on one mod or on the selected mods. Right-click a mod and open `Tools` (or use the `Mod Tools` button on a card in grid view). For NTE, only `Nahida Agent` is shown.

## Tool List

| Tool | Games | Description |
|---|---|---|
| `Nahida Agent` | All | Opens Nahida Agent for the selected mod. |
| [`Model Viewer`](/features/mod-manager/model-viewer) | All except NTE | Shows the mod's 3D model and toggle states. On a card, use the `Open in model viewer` button. |
| `Texture Resizer` | All | Resizes the mod's DDS textures and saves them to the original files. |
| `XXMI Menu Maker` | All | Generates an in-game menu from the mod's toggles. Opens on the Tools screen. |
| `Body Shape (Beta)` | All | Adjusts the mod's mesh using painted regions or bone weights. |
| `Touch Profile (Beta)` | All | Converts the mod into a touch-reactive variant with configurable zones. |
| `Vulkan Outline Fix` | EFMI | See [Vulkan Outline Fix](#vulkan-outline-fix). |
| `Liquid emitter (Beta)` | EFMI, GIMI, SRMI, WWMI, ZZMI | Places liquid emitters on the mod's mesh and hooks them into its INI. |
| `Find Conflict Mods` | All | See [Find Conflict Mods](#find-conflict). |
| [`Toggle presets`](/features/mod-manager/presets#toggle-presets) | All except NTE | Shown in the mod menu only. |

## Animation conversion {#animation}

Choose a conversion from the mod's Tools menu. Both tools create a new mod folder and disable the original. Keep the original folder for restoration.

- `Animation interpolation` (GIMI, SRMI, ZZMI, EFMI) — Review the meshes to interpolate and the extra disk space before applying.
- `Video texture conversion` — Converts texture sequences to H.264 video. Check the result for compression artifacts.

## Merge Mods (Beta) {#merge}

Combines several mods into one mod whose variants are switched with keys in game. Available for GIMI, SRMI, ZZMI, HIMI, WWMI, and EFMI games.

1. Select `Merge mods (Beta)` in the `More options` menu above the mod list.
2. Click two or more mods to select them, then click `Next`. `Cancel merge` or `Esc` leaves merge mode.
3. In the `Merge mods` dialog, set the following and click `Merge`.
   - `Name`: The name of the merged mod.
   - `Next key` / `Previous key`: The keys that switch between the mods in game.
   - `Save to`: `Current folder` or `New folder`.
   - `Merge type`: `Classic` or `Namespace`. If a selected mod cannot use classic merge, only `Namespace` can be selected.
   - `Include vanilla slot`: Adds the unmodded state to the variants. Available only with `Namespace`.
   - Mod list: The up and down buttons change the switching order. `Group with next` groups a mod with the next one into a nested group, and `Ungroup` dissolves the group.

## Find Conflict Mods {#find-conflict}

Keeps the selected mod enabled and disables the other mods half at a time to find the mod that conflicts with it. If the mod is disabled, enable it first.

## Fix {#fix}

Run fix tools from the `Fix` section of the mod menu (or from the card's `Mod Tools` menu).

- `Preset`, `Fix Tool`: Run the presets and fix scripts registered in Fix Tool Manager on the Tools screen. Python fix tools require Python to be installed.
- **Wuwa Mod Fixer**: Shown for WWMI games and games whose importer is `None`. It is installed the first time you run it, and a newer version is offered when available. Choose options and run it on the `Fix Mod` tab; restore backups on the `Rollback` tab.
- **ZZMI Mod Fixer**: Shown for ZZMI games. It has the `Hash Fix`, `Jane Remap`, `Dialyn Remap`, and `Rollback` tabs.

Wuwa Mod Fixer and ZZMI Mod Fixer can also be run on a whole folder from `Tools` in the sidebar folder menu or in the `More options` menu above the mod list.

`Settings → Tools → Wuwa Mod Fixer → Mod fix notifications` is on by default. If you register a WWMI game without Wuwa Mod Fixer installed, Desktop offers to install it once. With v4.0.0 or later and compatible rules, Desktop checks enabled mods, including newly added, changed and re-enabled mods. Checks leave mod files unchanged.

`dHash fix notifications` is off by default. Mods that only need dHash conversion won’t appear in notifications. If a mod needs other fixes, the notification counts only the files affected by those fixes. The manual `dHash conversion` option stays on by default, even when you open the Fixer from a notification.

For one mod, select `Open Fixer` in the title bar notification. For multiple mods, select `View list` to see INI and asset counts and choose a mod. Run the fix from the options dialog. After you select `Dismiss`, the warning reappears only when Wuwa Mod Fixer reports a different set of affected file paths or different fixes.

Desktop skips automatic checks for mods containing disabled subfolders or links because the Fixer cannot exclude those paths.

For ZZMI mods, `Automatically inspect mods for required fixes` in [Mod Settings](/features/mod-manager/settings) controls checks on download and import. Select `Open Fixer` in the notification to open ZZMI Mod Fixer.

## Vulkan Outline Fix {#vulkan-outline-fix}

For Arknights: Endfield (EFMI) mods only. On Vulkan, some parts of a mod are drawn again in the outline pass and look opaque. This tool lists those parts by INI file; select the parts to keep out of the outline pass and apply.

- `Revert`: Restores the original file.

After applying, press `F10` in game to reload mods.

## Set Character {#set-character}

When a sidebar folder has a character set, the mods in it and its subfolders use that character's toon style, motions, and original data in the [Model Viewer](/features/mod-manager/model-viewer). See [Character Data](/features/mod-manager/character-data).

1. Right-click a folder in the sidebar and select `Set Character…`.
2. Select the `Game` and `Character`, then click `Save`.

To remove the character, click `Clear` in the same dialog.

## Other Mod Menu Items

- `Rename`: Renames the mod folder.
- `Open CMD`: Opens a command prompt in the mod folder.
- `View on GameBanana`: Opens the GameBanana page of a mod downloaded from GameBanana.
