# Blender Live Preview

Blender Live Preview shows the XXMI mod being edited in Blender in the [Model Viewer](/features/mod-manager/model-viewer) as you edit it, without exporting. It supports Genshin Impact (GIMI), Honkai: Star Rail (SRMI), and Zenless Zone Zero (ZZMI) mods.

Open it by selecting `Blender Live Preview (Beta)` on the Tools screen.

::: info
Requires Blender 3.6 or later and the Nahida Live Link add-on.
:::

## Install the Add-on

The PC's detected Blender 3.6 or later installations and their add-on status are listed here. Click `Install` or `Update` to install and enable the add-on in Blender.

If installation fails, close the running Blender instance or remove any manually installed copy of the add-on first. If the Blender executable cannot be found, enable Nahida Live Link under Edit > Preferences > Add-ons in Blender.

## Connect

1. Turn on Blender Live Preview with the switch at the top of the screen.
2. When the Nahida Live Link add-on is enabled in Blender, Blender appears in the `Connected Blender instances` list.
3. For the connected Blender, set the following and click `Open in model viewer`.
   - `Game`: The mod's game. It is set automatically when the scene names its game.
   - `Character for game motions`: The character used for [character data](/features/mod-manager/character-data). It is preselected from the object names.

If the connected add-on is older than the version bundled with the app, a warning and an update button are shown.

## Live Updates

While the Model Viewer is open, meshes and textures edited in Blender are shown in the viewer immediately. When the structure changes, for example when an object is added, the scene is reloaded.
