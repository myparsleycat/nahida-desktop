# Features

This section describes the screens in the navigation rail on the left.

## Transfers {#transfers}

Shows the status of downloads and uploads. You can pause, resume, and retry transfers. Concurrency and the download bandwidth limit are set in [Settings → Transfer](/features/settings#transfer).

During upload, `Checking existing files` identifies files already on the server. The spinner changes to a processed item count once the total is known.

## [GameBanana](/features/gamebanana)

Browses and downloads GameBanana mods without opening a web browser. Signing in is optional and only needed for account actions such as liking a mod.

## [Mod Manager](/features/mod-manager/)

Enables, disables, organizes, and [previews](/features/mod-manager/previews) mods for each registered game. It also manages [presets and toggle presets](/features/mod-manager/presets), and opens the [mod tools](/features/mod-manager/mod-tools) for a selected mod, including the [Model Viewer](/features/mod-manager/model-viewer).

Manage mods while playing with [In-game overlay](./game-overlay).

## Tools

The Tools screen includes the following features.

- [Live wallpaper](./live-wallpaper)
- [4001 Fixer](/features/mod-tools/dll-builder)
- [Persist Toggles](/features/mod-tools/persist-toggles)
- XXMI Menu Maker
- Toggle Viewer Generator
- Fix Tool Manager
- Mod Bisect
- Body Shape (beta)
- Touch Profile (beta)
- [Blender Live Preview (beta)](/features/mod-manager/blender-live-preview)

[Mod tools](/features/mod-manager/mod-tools) that work on a single mod, such as the Model Viewer, Texture Resizer, Vulkan Outline Fix, Liquid Emitter, and Find Conflict Mods, are opened from the mod's context menu in the Mod Manager.

## Nahida Agent

An in-app assistant that works with your mods. It appears in the navigation rail after a provider and model are configured in [Settings → Nahida Agent](/features/settings#nahida-agent).

## [XXMI](/others/set-up-xxmi)

Chooses whether games start through the built-in launcher or an installed XXMI Launcher, and manages importer packages, XXMI libraries, ReShade, and per-game settings.

## Drive, Shared Drive, and Backup {#drive}

Uploads files to and downloads files from Nahida Drive, imports Shared Drive links into your drive, and backs up mod folders on a schedule. These screens appear after you sign in with a nahida.live account.

In Shared Drive, enter the share link and its password if required, then select the folder to import.

In Backup, select game mod folders or additional folders and schedule backups or enable change detection. To restore, choose a backup, select the folders to recover, and specify an empty destination folder.

## [Settings](/features/settings)

Sets app behavior, updates, Drive, transfers, the network proxy, the GitHub token, Nahida Agent, and problem reports. Mod Manager settings are in [Mod Settings](/features/mod-manager/settings).
