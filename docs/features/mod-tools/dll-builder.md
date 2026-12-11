# 4001 Fixer

The `4001` error (illegal program detected) in Genshin Impact is often resolved by using a DLL built from the `XXMI-Libs-Package` source instead of the default DLL that ships with XXMI.

The `4001 Fixer` builds a replacement `d3d11.dll` or applies PE padding diversification to the existing DLL.

## Install Required Build Tools

The build tools must be installed manually. Git is not required: on the first build, Nahida Desktop downloads a portable Git (MinGit, about 40 MB) and uses it from its app data folder.

1. Download and run [Visual Studio 2026 Build Tools](https://aka.ms/vs/stable/vs_buildtools.exe).
2. Select **Desktop development with C++**. Under **Individual components**, include the latest **MSVC x64/x86 build tools** and **Windows 11 SDK (10.0.26100)**.

The verified `myparsleycat` releases from `v1.3.4-nhd.34` through `v3.0.1` require Visual Studio 2026 18.12 or later, MSVC 14.52 or later, and Windows SDK `10.0.26100.0`. [Build requirements](https://github.com/myparsleycat/XXMI-Libs-Package-Forked/blob/v3.0.1/README.md)

- Releases from `v1.3.4-nhd.41` through `v3.0.1` require Python 3 (`python`) on `PATH` to generate shader headers. [Shader build configuration](https://github.com/myparsleycat/XXMI-Libs-Package-Forked/blob/v1.3.4-nhd.41/DirectX11/DirectX11.vcxproj)
- Releases from `v2.0.1` through `v3.0.1` also require CMake 3.28 or later (`cmake`) on `PATH` to build SafetyHook. [SafetyHook build configuration](https://github.com/myparsleycat/XXMI-Libs-Package-Forked/blob/v2.0.1/ThirdPartyLibs/SafetyHook/CMakeLists.txt)

### Versions that use MSVC v143

SpectrumQT releases through `v1.4.6` and the verified `myparsleycat` releases from `v1.2.2-nhd.10` through `v1.3.3-nhd.33` use `v143`. Add **MSVC v143 - VS 2022 C++ x64/x86 build tools** under **Individual components** in Visual Studio 2026 Build Tools. You can also use [Visual Studio 2022 Build Tools](https://aka.ms/vs/17/release/vs_BuildTools.exe) with `v143` and a Windows 10 or 11 SDK.

## Set Up XXMI

This feature requires XXMI to be set up first. See [Set Up XXMI](/others/set-up-xxmi).

## Build the DLL

The build screen has the following options:

- **Provider**: The `XXMI-Libs-Package` repository to build. `myparsleycat` builds the `XXMI-Libs-Package-Forked` fork.
- **Version**: The XXMI library version to build.
- **Target GIMI Importer**: The GIMI importer that receives the built DLL. Only GIMI importers are listed because the `4001` error occurs only in Genshin Impact.

Click **Start Build** to start the build. If it fails because Windows SDK headers (such as `crtdbg.h`) or the required SDK version cannot be found, installation or repair guidance is shown. If the SDK is already installed, repair the installation in Visual Studio Installer, or set **Visual Studio path** to the install folder or `vcvars64.bat` of a Visual Studio or Build Tools installation that has the required toolset and SDK.

For versions with known requirements, the Fixer checks Visual Studio before downloading the source. If a saved path points to an incompatible installation, click **Clear saved path** to search automatically or save the path to a compatible installation.

## Diversify DLL Padding

The **Diversify DLL Padding** tab diversifies the PE padding bytes of the selected GIMI importer's `d3d11.dll` without changing the DLL layout. It creates a `pepd` backup in the same folder first, and shows a restore action while the diversified DLL is in place.

## System Folders and Administrator Permission

If the GIMI importer is in a protected location such as `C:\Program Files\`, Windows shows a UAC prompt when the DLL is installed. Denying the prompt fails the operation. If the game is using `d3d11.dll`, the file cannot be replaced; close the game first.

## Unsafe Mode

Unless **Unsafe Mode** is on, XXMI shows a warning for DLLs that are not officially provided. Applying a DLL with the 4001 Fixer turns on Unsafe Mode for the GIMI importer. If a warning about an invalid `d3d11.dll` signature still appears, turn it on manually:

- **Built-in launcher**: On the XXMI page, open the GIMI importer and turn on `Unsafe mode` on the `Advanced` tab.
- **XXMI Launcher**: Turn on Unsafe Mode in the XXMI Launcher settings.

Then restart the game. To return to the signed DLL with the built-in launcher, click `Restore official DLL` on the importer's `Packages` tab.
