# 4001 Fixer

《原神》的 `4001` 错误（检测到非法程序）通常可以通过使用从 `XXMI-Libs-Package` 源码构建的 DLL 替代 XXMI 自带的默认 DLL 来解决。

`4001 Fixer` 可以构建用于替换的 `d3d11.dll`，或对现有 DLL 进行 PE 填充多样化处理。

## 安装必需的构建工具

构建工具需要手动安装，但无需另行安装 Git，应用会在首次构建时自动准备。

1. 下载并运行 [Visual Studio 2026 Build Tools](https://aka.ms/vs/stable/vs_buildtools.exe)。
2. 选择**使用 C++ 的桌面开发**，并在**单个组件**中选中最新版 **MSVC x64/x86 生成工具**和 **Windows 11 SDK** 后安装。

根据所选库版本，可能还需要将 `Python 3` 或 `CMake` 加入 `PATH`，旧版本则需要 **MSVC v143 - VS 2022 C++ x64/x86 生成工具**（或 [Visual Studio 2022 Build Tools](https://aka.ms/vs/17/release/vs_BuildTools.exe)）。开始构建前，应用会先检查所需工具并提示缺失项。

## 连接 XXMI

使用此功能前，需要先完成 XXMI 设置。详情请参阅[连接 XXMI](/zh-CN/others/set-up-xxmi)。

## 构建 DLL

构建页面包含以下选项：

- **提供方**：选择要构建的 `XXMI-Libs-Package` 仓库。`myparsleycat` 会构建 `XXMI-Libs-Package-Forked` 分支仓库。
- **版本**：选择要构建的 XXMI 库版本。
- **目标 GIMI Importer**：选择应用该 DLL 的 GIMI Importer。`4001` 错误只出现在《原神》中，因此只列出 GIMI Importer。

点击 **开始构建** 开始构建。如果找不到所需的构建工具或 SDK，请按界面提示安装或修复，或手动指定 **Visual Studio 路径**。

## 多样化 DLL 填充

**多样化 DLL 填充** 选项卡会在不改变功能的情况下对所选 GIMI Importer 的 `d3d11.dll` 进行变体处理。处理前会自动备份原文件，随时可以恢复。

## 系统文件夹与管理员权限

如果 GIMI Importer 位于 `C:\Program Files\` 等受保护的位置，安装 DLL 时 Windows 会显示 UAC 提示；若拒绝授权，操作将会失败。如果游戏正在使用 `d3d11.dll`，则无法替换该文件，请先关闭游戏。

## 不安全模式

未开启 **不安全模式** 时，XXMI 会对非官方提供的 DLL 显示警告。通过 4001 Fixer 应用 DLL 时，会自动为 GIMI Importer 开启不安全模式。如果仍看到 `d3d11.dll` 签名无效的警告，请手动开启：

- **内置启动器**：在 XXMI 页面中打开 GIMI Importer，然后在 `高级` 选项卡中开启 `不安全模式`。
- **XXMI Launcher**：在 XXMI Launcher 设置中开启 Unsafe Mode。

然后重新启动游戏。如果要在内置启动器中恢复为已签名的 DLL，请点击该 Importer `软件包` 选项卡中的 `恢复官方 DLL`。
