<div align="center">
  <img src="build/appicon.png" alt="Nahida Desktop" width="96" />

  <h1>Nahida Desktop</h1>

  <p>A mod manager and game launcher for 64-bit Windows.</p>

  <p>
    <img alt="Version" src="https://img.shields.io/github/v/release/myparsleycat/nahida-desktop?style=flat-square" />
    <img alt="License" src="https://img.shields.io/badge/license-GNU%20GPLv3-green?style=flat-square" />
    <img alt="Platform" src="https://img.shields.io/badge/platform-Windows-lightgrey?style=flat-square" />
    <img alt="Downloads" src="https://img.shields.io/github/downloads/myparsleycat/nahida-desktop/total?style=flat-square&label=Downloads" />
  </p>

  <p>
    <a href="https://github.com/myparsleycat/nahida-desktop/releases/latest/download/nahida-desktop-windows-amd64-installer.exe">Download installer</a> ·
    <a href="https://github.com/myparsleycat/nahida-desktop/releases/latest/download/nahida-desktop-windows-amd64.exe">Portable version</a> ·
    <a href="https://github.com/myparsleycat/nahida-desktop/releases/latest">Release notes</a> ·
    <a href="https://desktop.nahida.live/">Documentation</a>
  </p>
</div>

## Supported games

- **XXMI (3DMigoto)** — Genshin Impact, Honkai: Star Rail, Wuthering Waves, Zenless Zone Zero, Honkai Impact 3rd, Arknights: Endfield, and Azur Promilia.
- **Unreal Engine (`.pak`)** — Neverness to Everness.

## Features

- Download mods from GameBanana or drop folders and archives into Mod Manager.
- Save sets of enabled mods as presets and choose one before launching a game.
- Preview models and animations in 3D, including XXMI Mods Optimizer Zstandard-compressed assets, or use them in live wallpapers.
- Edit key bindings, resize textures, and find conflicting mods.
- Schedule mod backups and restore selected folders with a nahida.live account.

[Getting started](https://desktop.nahida.live/guide/getting-started.html) · [Feature guide](https://desktop.nahida.live/features/index.html) · [Troubleshooting](https://desktop.nahida.live/guide/troubleshooting.html)

## Development

[Build from source](https://desktop.nahida.live/guide/getting-started.html#build-from-source) with `task build`. See [AGENTS.md](AGENTS.md) for project commands.

<details>
<summary>Credits</summary>

- [Wuwa Mod Fixer](https://github.com/Moonholder/Wuwa_Mod_Fixer) by [Moonholder](https://github.com/Moonholder) — used to fix Wuthering Waves mods
- [ZZZ-Mod-Fixer](https://github.com/Vonksdesu/ZZZ-Mod-Fixer) maintained by [VonksDesuuu](https://github.com/Vonksdesu), based on the [original tool](https://gamebanana.com/tools/21671) by [petrascyll](https://gamebanana.com/members/2644630) — hash-fixing and remapping logic used by the native ZZMI Mod Fixer, licensed under the MIT License; see [the bundled notice](internal/tools/zzmi/NOTICE.md)
- [XXMI-Menu-Maker](https://github.com/XingNian-www/XXMI-Menu-Maker) by [星念](https://github.com/XingNian-www) — strict KeySwap mapping, GUI generation, and resource-rendering behavior used by the native XXMI Menu Maker, licensed under the MIT License; see [the bundled notice](internal/tools/menumaker/NOTICE.md)
- [HoyoToon](https://github.com/Hoyotoon/HoyoToon) (GPL-3.0), [UnityGenshinToonShader](https://github.com/kaze-mio/UnityGenshinToonShader) by kaze-mio (MIT), [StarRailNPRShader](https://github.com/stalomeow/StarRailNPRShader) (GPL-3.0), and Warfarin Studio's reconstruction of the Arknights: Endfield character shaders — references for the Model Viewer's toon shading
- [three.js](https://github.com/mrdoob/three.js) (MIT) — the Model Viewer's standard material, room environment lighting, and DFG lookup table are ported from r186
- Rayvich (RZMenu) — touch detection shaders used by Touch Profile
- [IBM Plex Sans KR](https://github.com/IBM/plex) and [Inter](https://github.com/rsms/inter) — UI fonts, licensed under the SIL Open Font License 1.1

The app downloads these projects on demand; they are not bundled:

- XXMI packages and libraries by [SpectrumQT](https://github.com/SpectrumQT/XXMI-Libs-Package), [SilentNightSound](https://github.com/SilentNightSound/GIMI-Package), and [leotorrez](https://github.com/leotorrez/ZZMI-Package), and [GI-FPS-Unlocker-Package](https://github.com/SpectrumQT/GI-FPS-Unlocker-Package)
- [ReShade](https://github.com/crosire/reshade) and [reshade-shaders](https://github.com/crosire/reshade-shaders) by crosire
- [Real-ESRGAN](https://github.com/xinntao/Real-ESRGAN) by xinntao and [realcugan-ncnn-vulkan](https://github.com/nihui/realcugan-ncnn-vulkan) by nihui
- [UniversalSigBypasser](https://github.com/rm-NoobInCoding/UniversalSigBypasser) by rm-NoobInCoding and [Ultimate ASI Loader](https://github.com/ThirteenAG/Ultimate-ASI-Loader) by ThirteenAG
- [Git for Windows](https://github.com/git-for-windows/git)
- The [models.dev](https://models.dev) model catalog

</details>

## License

Distributed under the [GNU GPLv3](LICENSE).

[![FOSSA Status](https://app.fossa.com/api/projects/git%2Bgithub.com%2Fmyparsleycat%2Fnahida-desktop.svg?type=large)](https://app.fossa.com/projects/git%2Bgithub.com%2Fmyparsleycat%2Fnahida-desktop?ref=badge_large)
