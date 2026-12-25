# Mod Settings

Settings → Mod sets how the Mod Manager behaves.

## Mod Management

<Screenshot name="mod-settings" alt="Mod management settings for archive extraction, folder moves, and disabled mod prefixes" />

| Setting | Default | Description |
|---|---|---|
| `Archive extraction path` | `Remove top-level folder` | How archives with a single top-level folder are extracted. |
| `Delete archive after extraction` | On | Deletes the original archive after extracting it to the mod folder. |
| `Move folder instead of copy` | On | Moves a folder dropped into the mod folder instead of copying it. |
| `Automatically inspect mods for required fixes` | On | Checks newly downloaded or added ZZMI mods and notifies you when a fix is available. |
| `Copy ShaderFixes on enable` | On | Copies the mod's ShaderFixes files into the importer's ShaderFixes folder when the mod is enabled. |
| `Disabled mod prefix style` | `DISABLED (space)` | The prefix added to the folder name when a mod is disabled. Both formats are recognized when enabling. |
| `Search for previews in subfolders` | Off | If a sidebar folder has no preview, searches the mod folders inside it. |
| `Toggle preset storage` | `Not selected` | Where [toggle presets](/features/mod-manager/presets#toggle-presets) are stored. Changing it moves the existing presets. |
| `Automatically select download target folder` | Off | Selects a mod folder whose name is similar to the download. Choose the download sources it applies to (`GameBanana`, `Nahida Live`, `Hui`, `Drive`); the default is `GameBanana`. |

The options of `Archive extraction path` are:

- `Remove top-level folder`: Removes the top-level folder and extracts its contents. Example: `mod.zip/a/b/mod.ini` → `b/mod.ini`
- `Keep archive paths`: Keeps the paths inside the archive. Example: `mod.zip/a/b/mod.ini` → `a/b/mod.ini`
- `Ask every time`: Choose in the `Choose extraction path` dialog each time a mod is added.

## Layout {#layout}

| Setting | Default | Description |
|---|---|---|
| `Sidebar layout` | `Row list` | Shows the sidebar as a `Row list` or a square `Preview grid`. |
| `Show model previews for mods without previews` | On | In grid view, shows a model image of the current toggle state for mods without an image or video. |
| `Mod grid layout` | `Responsive` | How grid view decides card widths and column counts. |

The options of `Mod grid layout` are:

- `Responsive`: Automatically adjusts column count based on `Responsive base card width`.
- `Fixed card width`: Keeps card width fixed and adjusts the column count.
- `Fixed column count`: Uses the specified number of columns when possible.

## Mod Compression

Compresses mod files to save disk space. Turn it on and off with the `Enable mod compression` switch.

- `Compression method`: The default is `XPRESS4K`.
  - `Zstd`: Compresses only large files in disabled mods. Files are restored when the mod is enabled.
  - `XPRESS4K`: Uses Windows file compression on all mod files. Mods stay usable while compressed.
- `Compression size threshold`: Minimum file size to compress with `Zstd`.
