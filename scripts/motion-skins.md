# Motion skin maps

Each game has a JSON file that maps vertex groups in a mod to joints in the
character's motion GLB. The viewer infers the joint for any group it can't
verify. If the motion file's SHA-256 has changed, the viewer ignores the
character's entire map.

## Update one character

Run these commands from the repository root. This example updates Claret
in ZZMI. If you already have the dump, skip the clone and use your local
`PlayerCharacterData` directory.

```powershell
git clone --filter=blob:none --no-checkout https://github.com/Satan1c/ZZ-Model-Importer-Assets.git .tmp/zz-dump-52ed5f3
git -C .tmp/zz-dump-52ed5f3 sparse-checkout set --no-cone '/PlayerCharacterData/Claret/hash.json' '/PlayerCharacterData/Claret/*-vb0=*.txt'
git -C .tmp/zz-dump-52ed5f3 checkout --detach 52ed5f319b35cc5ffc67b3d102ac9e5b064947cd
```

The [motion index](../internal/tools/model_viewer/character_motion_index.json)
gives the exact ID to pass to `--character` and the path to the compressed
motion file. For Claret, the importer expects
`.tmp/zz-map-motion/zzmi/claret.729057926749.glb.gz`. If the app has already
downloaded it, use `$HOME/.nahida-desktop/character-motion` as `$motions`.

```powershell
$motions = '.tmp/zz-map-motion'
node scripts/import-motion-skins.mjs zzmi .tmp/zz-dump-52ed5f3/PlayerCharacterData $motions --character claret
git diff HEAD -- internal/tools/model_viewer/zzmi_motion_skins.json
pnpm test
```

Repeat `--character` to update several IDs together. You only need the motion
files for those IDs. If any file fails verification or any selected character
has no matching draw, the importer leaves the JSON file untouched.

```powershell
node scripts/import-motion-skins.mjs gimi .tmp/gi-motion-assets/PlayerCharacterData .tmp/gi-motion-review --character xingqiu --character columbina
node scripts/import-motion-skins.mjs srmi .tmp/sr-motion-assets/PlayerCharacterData .tmp/sr-motion-review --character march-7th
```

If the motion file hasn't changed, you can supply just the new part.
The importer keeps the other parts and merges the starting indices of
draws that share an index buffer (IB) hash and joint mapping. If the
motion hash changes, supply every part you want to keep.

## Check coverage

```powershell
node scripts/import-motion-skins.mjs --status
node scripts/import-motion-skins.mjs --status gimi
```

`--status` reads the checked-in maps and the motion index. It counts a
character as mapped if the hashes agree and at least one part has a mapping.
A game can reach 100% coverage while individual outfits still use inference.

| Status | What to check |
| --- | --- |
| `missing` | No part has a mapping. Look for the character in the game dump. |
| `stale` | The index lists a different SHA-256. Rebuild the entry with the new motion file. |
| `orphaned` | The ID has disappeared from the index. Check for a rename before removing it. |

## Dump sources

Git tracks the generated maps. Keep the dumps and compressed GLBs under
`.tmp/`, which Git ignores.

| Game | Dump revision | Generated map |
| --- | --- | --- |
| ZZMI | [Satan1c/ZZ-Model-Importer-Assets · 52ed5f3](https://github.com/Satan1c/ZZ-Model-Importer-Assets/tree/52ed5f319b35cc5ffc67b3d102ac9e5b064947cd/PlayerCharacterData) | [zzmi_motion_skins.json](../internal/tools/model_viewer/zzmi_motion_skins.json) |
| SRMI | [Astute4533/SR-Model-Importer-Assets · 1398b85](https://github.com/Astute4533/SR-Model-Importer-Assets/tree/1398b85fa72204410fdec5c35fc89b5b898143f1/PlayerCharacterData) | [srmi_motion_skins.json](../internal/tools/model_viewer/srmi_motion_skins.json) |
| GIMI | [leotorrez/GI-Model-Importer-Assets · 3c2c149](https://github.com/leotorrez/GI-Model-Importer-Assets/tree/3c2c149a96adaec2a579c9d36d6be6ee57a93cc6/PlayerCharacterData) | [gimi_motion_skins.json](../internal/tools/model_viewer/gimi_motion_skins.json) |

Each character folder under `PlayerCharacterData` needs `hash.json` and one
`*-vb0=<hash>.txt` for each `position_vb`. You can skip the textures. Leave
the motion files compressed. The importer checks the SHA-256 of the
`.glb.gz` file before unpacking it.

**ZZMI** looks up meshes by vertex count. A smaller dump directory speeds
up single-character imports because the importer reads every candidate.

**GIMI and SRMI** match folder names to motion IDs, ignoring case and
hyphens. GIMI also strips a trailing `CN`. Add exceptions to `folderIds` in
[import-motion-skins.mjs](./import-motion-skins.mjs). For example,
`TravelerGirl` maps to `lumine`.

**Xingqiu's default outfit** comes from an [older GIMI dump](https://github.com/leotorrez/GI-Model-Importer-Assets/tree/c573deb4aba5ee49ec6f28b336587a97cb2d6029/PlayerCharacterData/Xingqiu).
The `Xingqiu` folder at the pinned revision contains his alternate outfit.
Copy `hash.json` and `XingqiuBody-vb0=25aed172.txt` from the older dump into
`PlayerCharacterData/XingqiuDefault/` alongside `Xingqiu/`.

## Rebuild a game

Omitting `--character` rebuilds the whole game. Start with a complete dump.

```powershell
node scripts/import-motion-skins.mjs gimi .tmp/gi-motion-assets/PlayerCharacterData .tmp/gi-motion-review
node scripts/import-motion-skins.mjs --status gimi
git diff HEAD -- internal/tools/model_viewer/gimi_motion_skins.json
pnpm test
```

If the rebuild would drop a draw or a verified group, the importer prints
the changes and stops before writing. Check the input folders first. A
partial checkout can look like a long list of deletions.

Use `--allow-removals` only after reviewing that list. It replaces the
selected characters with whatever the current inputs verify. Without
`--character`, the flag applies to the entire game. The importer always
rejects an empty result.

## Read a mapping

In [Columbina's map](../internal/tools/model_viewer/gimi_motion_skins.json),
IB hash `a6608821` has `skin: 0` and `joints: [41, 43]`. Game group 1
picks the second entry, 43. Use that index to look up the node in the
GLB at `skins[0].joints[43]`.

A `-1` leaves that group to inference. When a draw omits `joints`, the game
group number already indexes the skin's joint list. The `missing` array
lists exceptions.

The importer flips the X axis to compare game and GLB positions. Both
matching methods allow a weight difference of up to `2/255`.

- **Vertex order.** ZZMI and GIMI can use the skin's joint order directly
  if the vertex counts and order agree, each position is within 1 mm of
  its counterpart, and the weights match per joint.
- **Position.** SRMI uses this method for every draw. GIMI tries it when
  the first check fails. The importer rounds positions to 0.1 mm and
  requires matches for at least half the dump vertices. Two distinct
  positions must identify the same joint for a group. Conflicting evidence
  leaves the group unmapped.

To support another game, check how the viewer collects IB hashes and
starting indices, add the game and matching rules to the importer, and
register the map in [character_motion_map.go](../internal/tools/model_viewer/character_motion_map.go).
Cover any new dump format in [import-character-props.test.mjs](./import-character-props.test.mjs).
