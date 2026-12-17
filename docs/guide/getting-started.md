# Getting Started

## Download From GitHub Releases

The latest version is distributed as the following two Windows amd64 executables:

- [**nahida-desktop-windows-amd64-installer.exe**](https://github.com/myparsleycat/nahida-desktop/releases/latest/download/nahida-desktop-windows-amd64-installer.exe): Installer version
- [**nahida-desktop-windows-amd64.exe**](https://github.com/myparsleycat/nahida-desktop/releases/latest/download/nahida-desktop-windows-amd64.exe): Portable version that runs without installation

See the [GitHub Releases](https://github.com/myparsleycat/nahida-desktop/releases/latest) page for release notes and other assets.

`SHA256SUMS` on the release page lists the checksums of both files. Nahida Desktop runs on 64-bit Windows only. GameBanana sign-in uses the Microsoft Edge WebView2 Runtime; the installer includes it, while the portable version requires it to be installed beforehand.

## Install your first mod

1. For XXMI games, [set up XXMI](../others/set-up-xxmi), select the game folder, and install the importer package. For NTE or folder management, start at step 2.
2. In [Mod Manager](../features/mod-manager/games), choose `Add Game` from the game selector. Choose the installed importer. For NTE, select `NTE` and its installation folder. To manage files only, choose `None` and a mod folder.
3. Select a destination folder in the sidebar and drop a mod folder or archive onto the list. For [GameBanana](../features/gamebanana) downloads, choose Mod Manager as the destination.
4. Click the mod if it is disabled. Launch the game and check the result. If you chose `None`, launch the game separately.

To inspect a model without launching the game, right-click the mod and choose [Tools → Model Viewer](../features/mod-manager/model-viewer).

## Build From Source

Building requires the following tools:

- Go (the version specified in `go.mod`)
- Task v3
- Rustup, Visual Studio C++ Build Tools, Windows SDK (amd64)

```sh
git clone https://github.com/myparsleycat/nahida-desktop.git
cd nahida-desktop
go install github.com/go-task/task/v3/cmd/task@v3.53.1
task build
```

`task build` creates the Windows executable at `bin/nahida-desktop.exe`.
