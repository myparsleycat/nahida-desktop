# 快速开始

## 从 GitHub Releases 下载

最新版本提供以下两种 Windows amd64 可执行文件：

- [**nahida-desktop-windows-amd64-installer.exe**](https://github.com/myparsleycat/nahida-desktop/releases/latest/download/nahida-desktop-windows-amd64-installer.exe)：安装程序版本
- [**nahida-desktop-windows-amd64.exe**](https://github.com/myparsleycat/nahida-desktop/releases/latest/download/nahida-desktop-windows-amd64.exe)：无需安装即可运行的便携版本

发行说明和其他文件位于 [GitHub Releases](https://github.com/myparsleycat/nahida-desktop/releases/latest) 页面。

发布页面中的 `SHA256SUMS` 列出了这两个文件的校验和。Nahida Desktop 仅支持 64 位 Windows。GameBanana 登录使用 Microsoft Edge WebView2 Runtime；安装程序版本会自动附带安装，使用便携版本则需提前自行安装。

## 应用第一个模组

1. 对于 XXMI 游戏，请先[设置 XXMI](../others/set-up-xxmi)，指定游戏文件夹并安装导入器包。异环或仅管理文件夹的用户从第 2 步开始。
2. 在[模组管理器](../features/mod-manager/games)的游戏选择器中选择 `添加游戏`，然后选择已安装的导入器。异环请选择 `NTE` 和安装文件夹。仅管理文件时，选择 `无` 和模组文件夹。
3. 在侧栏选择目标文件夹，将模组文件夹或压缩包拖入列表。从 [GameBanana](../features/gamebanana) 下载时，选择模组管理器作为保存位置。
4. 如果模组已禁用，点击即可启用。启动游戏并检查效果。如果选择了 `无`，请单独启动游戏。

要在游戏外查看模型，右键点击模组，选择[工具 → 模型查看器](../features/mod-manager/model-viewer)。

## 从源码构建

构建需要以下工具：

- Go（`go.mod` 中指定的版本）
- Task v3
- Rustup, Visual Studio C++ Build Tools, Windows SDK (amd64)

```sh
git clone https://github.com/myparsleycat/nahida-desktop.git
cd nahida-desktop
go install github.com/go-task/task/v3/cmd/task@v3.53.1
task build
```

`task build` 会在 `bin/nahida-desktop.exe` 创建 Windows 可执行文件。
