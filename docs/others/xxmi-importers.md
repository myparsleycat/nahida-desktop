# Importer settings

In [XXMI](./set-up-xxmi), choose the built-in launcher and select an importer from the sidebar.

## Importer tabs

- **General**: Game folder, mod folder, importer icon, how the game starts (directly, Steam, Epic Games, or a custom command), and DLL injection options.
- **Packages**: Importer package and XXMI library versions. The library provider can be SpectrumQT or the myparsleycat fork.
- **Game settings** (GIMI, SRMI, HIMI, and WWMI only): FPS unlock, HDR, texture detail, and other per-game options. Genshin Impact uses GI FPS Unlocker.
- **Advanced**: 3DMigoto options such as hunting mode, unsafe mode, log level, mod key bindings, and custom commands.
- **d3dx.ini**: Edits `d3dx.ini` settings.
- **Tools**: Creates the Quick Start desktop shortcut, repairs the runtime or package, optimizes mod INI files, and turns on logging mode to collect logs and crash dumps for a problem report.
- **Runtimes** (importers that have runtimes only): Global mods that tools install into the game's Mods folder, with automatic updates on launch.

## ReShade, OptiScaler and launcher management

The `ReShade` page installs ReShade and its official effect packages and sets a shared preset folder.

`Manage` shows pending updates, global options, pre-launch checks, cache cleanup, and resets the built-in launcher.

### OptiScaler

Turn on **General → OptiScaler** for each importer in the built-in launcher. It is off by default. The 3DMigoto runtime requires **DLL injector** set to `Native`.

The [OptiScaler installation guide](https://github.com/optiscaler/OptiScaler/wiki/Installation) advises against use in online games. Anti-cheat detection may result in an account ban.

- **OptiScaler → Version** applies to all importers. By default, it downloads the latest stable release on first launch, or you can pin a specific version.
- Under **Per-game settings**, select the importer, adjust upscaling, frame generation, sharpness, FPS limit, overlay, and shortcuts, then click **Save**. Select **Reload** if `OptiScaler.ini` was changed from the in-game overlay.
- Press `Insert` to open the overlay by default. Available features depend on the game, rendering API, and GPU.
- If a manual OptiScaler installation already exists in the game folder, launch is blocked to avoid conflicts. When using built-in ReShade together, keep `[Plugins] LoadReshade` in `OptiScaler.ini` set to `auto` or `false`.

## DLL Injector

`DLL injector` on an importer's `General` tab selects how the runtime DLL is loaded:

- `Existing launcher`: The default. Uses the runtime's own loader.
- `Native`: Directly injects the runtime and extra DLLs into 64-bit games. If `Injection mode` is `Bypass`, only extra DLLs are injected.
