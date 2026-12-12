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

## ReShade and launcher management

The `ReShade` page installs ReShade and its official effect packages and sets a shared preset folder.

`Manage` shows pending updates, global options, pre-launch checks, cache cleanup, and resets the built-in launcher.

## DLL Injector

`DLL injector` on an importer's `General` tab selects how the runtime DLL is loaded:

- `Existing launcher`: The default. The runtime is loaded by its own hook or loader.
- `Native`: The runtime and extra DLLs are injected directly into 64-bit games instead of through hooks.

If `Injection mode` is `Bypass`, only the extra DLLs are injected.

`Native` does not need the XXMI loader (`3dmloader.dll`) or the legacy 3DMigoto loader, so a legacy runtime can inject extra DLLs without the XXMI libraries. It works only with 64-bit games, and waits for the game process and each DLL up to the `Game start timeout (seconds)`.
