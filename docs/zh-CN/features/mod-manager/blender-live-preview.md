# Blender 实时预览

Blender 实时预览会在 [模型查看器](/zh-CN/features/mod-manager/model-viewer) 中实时显示正在 Blender 中编辑的 XXMI 模组，无需导出。支持原神 (GIMI)、崩坏：星穹铁道 (SRMI) 和绝区零 (ZZMI) 模组。

在工具界面中选择 `Blender 实时预览 (测试版)` 打开。

::: info
需要 Blender 3.6 或更高版本以及 Nahida Live Link 插件。
:::

## 安装插件

列表中会显示电脑上检测到的 Blender 3.6 及以上版本及插件状态，点击 `安装` 或 `更新` 即可安装并在 Blender 中启用插件。

如果无法安装，请先关闭正在运行的 Blender 或移除先前手动安装的插件副本。找不到 Blender 可执行文件时，请在 Blender 的“编辑 > 偏好设置 > 插件”中手动启用 Nahida Live Link。

## 连接

1. 使用界面顶部的开关开启 Blender 实时预览。
2. 在 Blender 中启用 Nahida Live Link 插件后，Blender 会显示在 `已连接的 Blender` 列表中。
3. 为已连接的 Blender 设置以下项目，然后点击 `在模型查看器中打开`。
   - `游戏`：选择模组的游戏。场景中能识别游戏时会自动设置。
   - `用于游戏动作的角色`：选择用于 [角色数据](/zh-CN/features/mod-manager/character-data) 的角色。会根据对象名称推测并预先选择角色。

已连接的插件比应用内置版本旧时，会显示警告和更新按钮。

## 实时反映

模型查看器打开期间，在 Blender 中编辑的网格和贴图会立即反映到查看器中。添加对象等导致结构变化时，会重新加载场景。
