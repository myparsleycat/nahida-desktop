# Troubleshooting

## I can't select an importer

Open [XXMI](../others/set-up-xxmi) and check which launcher is selected. With the built-in launcher, select the game folder and install the importer package. Return to [game settings](../features/mod-manager/#games) and select the installed importer.

## Two mods conflict

Enable the mod you want to keep and run [Find conflicts](../features/mod-manager/mod-tools#find-conflict). The tool disables other mods in batches. Check the result in the game after each round. For mods affected by a game update, check the [game-specific fixers](../features/mod-manager/mod-tools#fix).

## A model is missing textures or motion

Check the [character assignment](../features/mod-manager/character-data). Character motion requires available motion data and a mesh with bone weights. If a part shows the original game texture, check its [texture source](../features/mod-manager/model-viewer#texture-choice).

## I see notices but no mod panel

Enable the mod manager under [In-game overlay](../features/game-overlay). Focus the game and press the configured shortcut. The default is `Ctrl+Shift+F12`.

## An upload shows no byte progress

Check the [transfer status](../features/#transfers). While the server checks existing files, progress is measured in items. A spinner appears until the total is known.

## Report a problem

In [Settings → Report a problem](../features/settings#report-a-problem), include the game, steps to reproduce, expected result, and actual result. Attach a screenshot or logs if needed.
