# Manage games

Check which importer your game uses before adding it to [Mod Manager](./).

## Add a Game

Choose `Add Game` from the game selector at the bottom of the sidebar.

<Screenshot name="add-game" alt="Add Game dialog with GIMI selected" />

- **Game Name**: The name shown in the game selector.
- **Importer**: Selects how the game loads mods. The default is `None`.
  - `None`: Select any folder as the `Mod folder path`. The game cannot be launched from Nahida Desktop.
  - An XXMI importer (`GIMI`, `SRMI`, `WWMI`, `ZZMI`, `HIMI`, `EFMI`, `APMI`): The importer's Mods folder is used as the mod folder. Importers that are not installed are marked `Not installed` and cannot be selected. Before [XXMI is set up](/others/set-up-xxmi), an `Open Importer settings` button is shown.
  - `NTE`: Select the `NTE install folder`. The initial game name is `NTE`. If you select a `Custom mod folder`, the game's Mods folder is linked to it. Nahida Desktop installs the files the game needs to load mods.

## Edit a Game

Select a game, then choose `Edit Game` from the same menu. The dialog changes the importer and mod folder path, and `Display order` changes the game's position in the game selector. Choose `Rename Game` to change the name.

`Delete Game` removes the game from the list. The game's presets are deleted too, and this cannot be undone.

## Launch a Game

Select a game in the game selector and click the `Launch game` button to launch it with mods.

- XXMI games use the launcher chosen on the [XXMI](/others/set-up-xxmi) page. If game settings that keep mods from applying, or uncompressed textures, are found before launch, a confirmation dialog is shown.
- For NTE, set the game's launcher path in the `Set launcher path` dialog the first time you launch it.
- Games whose importer is `None` cannot be launched.

After registration, [add mods](./#add-mods) to the selected game.
