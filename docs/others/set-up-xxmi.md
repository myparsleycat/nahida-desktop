# Set Up XXMI

The XXMI page in the navigation rail chooses how games start and manages the XXMI importers. Set it up before adding XXMI games to the Mod Manager or using the tools that need XXMI.

## Choose a Game Launcher

Select a launcher in the upper right of XXMI.

- **Built-in**: Nahida Desktop installs and updates the importer packages and XXMI libraries itself and starts the games.
- **XXMI Launcher**: Nahida Desktop uses an installed XXMI Launcher.

`Built-in` is the default. Settings for both are kept when you switch.

## Built-in Launcher

<Screenshot name="xxmi" alt="Built-in launcher with the importer list expanded and the root folder set" />

1. Set the `Importer root folder`. Each importer is installed in its own subfolder here.
2. If an XXMI Launcher installation is found while no importer is configured yet, you can import its settings. Packages and XXMI libraries are installed fresh, and you choose whether `Mods` and `d3dx_user.ini` stay in the XXMI Launcher folder or move to the new importer folders.
3. Expand `Not installed` in the sidebar and select an importer. Set the game folder on the `General` tab and install the package on the `Packages` tab.

For Azur Promilia (APMI), choose Nexon or direct launch (Yostar) to match your client. Set the game process name if automatic detection is ambiguous.

After installation, [register the game](../features/mod-manager/games). For package versions, game options and repairs, see [Importer settings](./xxmi-importers).

## XXMI Launcher

1. Enter the XXMI Launcher folder in `XXMI Path` and click `Save`. If you did not change the installation directory, it is usually:

   ```txt
   %AppData%\XXMI Launcher
   ```

2. If you do not know where it is installed, click `Auto Scan`.

::: warning
`Auto Scan` searches all drives for XXMI Launcher. If several installations exist, it may select a different one, so check the detected path.
:::

After the path is saved, the page shows the enabled importers and lets you change the XXMI DLL and importer package versions.

## Pre-launch Checks

Both launchers can check for problems before a game starts: Genshin Impact's Dynamic Character Resolution, NVIDIA Smooth Motion, 3DMigoto logging, and uncompressed textures.

## Features That Need XXMI

- Launching XXMI games from the Mod Manager (Neverness to Everness games do not need XXMI)
- [4001 Fixer](/features/mod-tools/dll-builder)
- [Persist Toggles](/features/mod-tools/persist-toggles)
- Toggle Viewer Generator
