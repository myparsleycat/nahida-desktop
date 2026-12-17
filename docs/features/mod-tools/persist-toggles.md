# Persist Toggles

3DMigoto stores the values of toggle variables marked `persist` in `d3dx_user.ini`, not in the mod's INI file. If you run Reload (`F10`) while the mod is disabled, the value can be removed, and the mod's INI default applies when the mod is enabled again.

## How It Works

When this feature is on, Nahida Desktop watches each importer's `d3dx_user.ini` and writes the saved toggle values into the corresponding mod INI files. Toggle states then remain after the mod is disabled or reloaded.

## Copied Mods and Namespaces

Values are matched to each INI by its namespace. If two enabled INIs declare the same variable in the same namespace, that variable is skipped to avoid conflicts.

Because renaming a folder does not change an explicit `namespace = ...` inside an INI, copied mods will share the same namespace unless you give each copy a distinct namespace and update its references. Nahida Desktop does not edit namespaces automatically.

## Turn It On

Open `Persist Toggles` on the Tools page and turn on the switch. The log below the switch lists saved values and skipped variables.

::: warning
This feature requires XXMI to be set up first. See [Set Up XXMI](/others/set-up-xxmi).
:::
