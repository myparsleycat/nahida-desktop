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

- **OptiScaler → Version** applies to all importers. The default follows the latest supported stable 0.9 release from 0.9.3 onward. The first launch downloads the package. If an update fails, the launcher uses a verified local version. Pinning requires that exact version.
- Under **Per-game settings**, select the importer, adjust upscaling for each API, frame generation, sharpness, FPS limit, overlay and shortcuts, then select **Save**. The in-game overlay uses the same `OptiScaler.ini`. Select **Reload** to read external changes.
- Press `Insert` to open the overlay by default. Upscaling and frame generation depend on game inputs, rendering API and GPU. The launcher keeps the selected rendering API.
- The launcher stores OptiScaler outside the game folder and blocks duplicate installations. When using built-in ReShade, keep `[Plugins] LoadReshade` in `OptiScaler.ini` set to `auto` or `false`.

## DLL Injector

`DLL injector` on an importer's `General` tab selects how the runtime DLL is loaded:

- `Existing launcher`: The default. The runtime is loaded by its own hook or loader.
- `Native`: The runtime and extra DLLs are injected directly into 64-bit games instead of through hooks.

If `Injection mode` is `Bypass`, only the extra DLLs are injected.

`Native` does not need the XXMI loader (`3dmloader.dll`) or the legacy 3DMigoto loader, so a legacy runtime can inject extra DLLs without the XXMI libraries. It works only with 64-bit games, and waits for the game process and each DLL up to the `Game start timeout (seconds)`.
