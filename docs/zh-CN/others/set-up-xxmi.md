# 连接 XXMI

导航栏中的 XXMI 页面用于选择游戏的启动方式并管理 XXMI Importer。在模组管理器中添加 XXMI 游戏或使用需要 XXMI 的工具之前，请先完成设置。

## 选择游戏启动器

在 XXMI 右上角选择游戏启动器。

- **内置**：由 Nahida Desktop 自行安装和更新 Importer 包与 XXMI 库，并启动游戏。
- **XXMI Launcher**：Nahida Desktop 使用已安装的 XXMI Launcher。

默认为 `内置`。切换时，两种方式的设置都会保留。

## 内置启动器

<Screenshot name="xxmi" alt="内置启动器的未安装导入器列表和根目录设置" />

1. 设置 `导入器根目录`。每个 Importer 都会安装在此目录下各自的子文件夹中。
2. 如果在尚未配置任何 Importer 时找到已安装的 XXMI Launcher，可以导入其设置。软件包和 XXMI 库会重新安装，你可以选择让 `Mods` 和 `d3dx_user.ini` 保留在 XXMI Launcher 文件夹中，还是移动到新的 Importer 文件夹。
3. 展开侧边栏的 `未安装`，选择导入器。在 `常规` 选项卡设置游戏文件夹，然后在 `软件包` 选项卡安装导入器包。

使用 APMI 时，根据客户端选择 Nexon 或直接启动（Yostar）。若无法自动识别，请指定游戏进程名称。

安装完成后，在[模组管理器中添加游戏](../features/mod-manager/games)。有关软件包版本、游戏选项和修复，请参阅[导入器设置](./xxmi-importers)。

## XXMI Launcher

1. 在 `XXMI路径` 中输入 XXMI Launcher 文件夹，然后点击 `保存`。如果你没有修改安装位置，通常为：

   ```txt
   %AppData%\XXMI Launcher
   ```

2. 如果不知道安装位置，请点击 `自动扫描`。

::: warning
`自动扫描` 会在所有驱动器中查找 XXMI Launcher。如果存在多个安装，可能会选中其他安装，请确认检测到的路径。
:::

保存路径后，页面会显示已启用的 Importer，并可更改 XXMI DLL 和 Importer 包的版本。

## 启动前检查

两种启动器都可以在游戏启动前检查以下问题：《原神》的动态角色分辨率、NVIDIA 平滑运动、3DMigoto 日志记录以及未压缩的纹理。

## 需要 XXMI 的功能

- 从模组管理器启动 XXMI 游戏（《异环》无需 XXMI）
- [4001 Fixer](/zh-CN/features/mod-tools/dll-builder)
- [持久保存切换状态](/zh-CN/features/mod-tools/persist-toggles)
- Toggle Viewer 生成器
