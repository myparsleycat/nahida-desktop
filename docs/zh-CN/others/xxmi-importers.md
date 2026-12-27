# 导入器设置

在 [XXMI](./set-up-xxmi) 中选择内置启动器，然后从侧边栏打开要设置的导入器。

## 导入器选项卡

- **常规**：游戏文件夹、模组文件夹、Importer 图标、游戏启动方式（直接启动、Steam、Epic Games 或自定义命令）以及 DLL 注入选项。
- **软件包**：Importer 包和 XXMI 库的版本。库提供方可以是 SpectrumQT 或 myparsleycat 分支。
- **游戏设置**（仅 GIMI、SRMI、HIMI 和 WWMI）：FPS 解锁、HDR、纹理精度以及其他各游戏专属选项。《原神》使用 GI FPS Unlocker。
- **高级**：3DMigoto 选项，例如捕获模式、不安全模式、日志级别、模组按键绑定和自定义命令。
- **d3dx.ini**：编辑 `d3dx.ini` 设置。
- **工具**：创建 Quick Start 桌面快捷方式、修复运行时或软件包、优化模组 INI 文件，以及开启日志模式以收集用于问题反馈的日志和崩溃转储。
- **运行时**（仅限有运行时的 Importer）：由工具安装到游戏 Mods 文件夹中的全局模组，启动时会自动更新。

## ReShade、OptiScaler 与启动器管理

`ReShade` 页面用于安装 ReShade 及其官方效果包，并设置共享的预设文件夹。

`管理` 显示待处理的更新、全局选项、启动前检查和缓存清理，并可重置内置启动器。

### OptiScaler

在内置启动器中，分别为每个导入器启用 **常规 → OptiScaler**。此功能默认关闭。使用 3DMigoto 运行时时，需将 **DLL 注入器**设为 `Native`。

[OptiScaler 安装指南](https://github.com/optiscaler/OptiScaler/wiki/Installation) 不建议在联网游戏中使用。反作弊软件检测到后可能导致账号被封禁。

- 在**默认发布渠道**中选择稳定版或每夜构建版，可跟随最新版本或固定版本。在**游戏发布渠道**中选择**使用默认设置**，或为当前游戏单独指定渠道和版本。各渠道的设置和插件分别保存。
- 通过**插件 → 插件文件夹 → 打开文件夹**添加可信的 ASI 文件，启用**加载 ASI 插件**并保存。该文件夹下的所有 ASI 文件都会运行。修改后请重新加载列表。
- 选择 **MFG Unlocker → 与每夜构建版一起安装**，仅将当前游戏切换到每夜构建版并安装 [MFG Unlocker](https://github.com/dashdogy/MFG-Unlocker/blob/main/docs/optiscaler.md)。已使用每夜构建版时，选择**安装**即可。更新前需确认，**移除**后会保留其他插件和用户文件。不支持带反作弊功能的游戏。
- 在支持 XeMFG 的 DirectX 12 游戏中，开启**帧生成**，选择游戏支持的输入，将输出设为 **XeFG**，将**帧生成倍数**设为 **3×**。使用每夜构建版时，如果输入和输出均为 **XeFG**，或输入为 **NvngxFG**，请将**覆盖游戏的帧生成倍数**设为 **3×**。使用 **DLSSG** 输出时，NVIDIA DLSS MFG 对应 **None (DLSSG)**，XeMFG 对应 **MFG Unlocker**。请将列出的库文件手动添加到 **Streamline** 文件夹，然后重新加载。实际可用的倍数取决于 GPU、图形 API 和游戏。
- 在 **各游戏设置** 中选择导入器，设置超分辨率、帧生成、锐度、帧率上限、叠加层和快捷键后点击 **保存**。在游戏内叠加层修改设置后，可点击 **重新加载** 同步。
- 默认按 `Insert` 打开叠加层。支持的功能取决于游戏、图形 API 和 GPU。
- 如果游戏文件夹中已有手动安装的 OptiScaler，为避免冲突会阻止启动。同时使用内置 ReShade 时，请将 `OptiScaler.ini` 中的 `[Plugins] LoadReshade` 设为 `auto` 或 `false`。

## DLL 注入器

Importer 页面 `常规` 选项卡中的 `DLL 注入器` 用于选择加载运行时 DLL 的方式：

- `现有启动器方式`：默认值。由运行时自身的加载器加载。
- `Native`：将运行时和额外 DLL 直接注入 64 位游戏。`注入方式` 为 `Bypass` 时，仅注入额外 DLL。
