# Nahida Agent

## 连接模型

1. 打开[设置 → Nahida Agent](./settings#nahida-agent)，选择提供方，再选择模型或输入模型 ID。
2. 输入 API 密钥。部分提供方也支持通过 ChatGPT 登录。使用自定义提供方时，请核对协议、端点和图片输入支持情况。
3. 点击**测试连接**，确认收到响应后保存。检查导航栏中是否出现 Nahida Agent。

## 检查单个模组

在[模组管理器](./mod-manager/)中右键点击模组，选择**工具 → Nahida Agent**。确认输入框下方显示该模组的名称。从导航栏打开时，范围包括所有游戏的 Mods 文件夹。**新建对话**会保留当前范围。

> 请列出这个模组的 INI 文件中定义的切换按键，并标明每个按键所在的文件和配置节。请勿修改文件。

支持图片输入的模型每条消息最多可附加 4 张图片，每张不超过 5 MB。发送给提供方前，请移除图片中的个人信息。

## 批准修改前

先[备份文件](./backup)。收到批准请求时，核对目标和操作，再选择**批准一次**或**拒绝**。Python 和 PowerShell 脚本以当前 Windows 账号的权限运行，可以访问模组文件夹以外的文件。已启用的 MCP 工具会自动运行。

**回退到此消息**只会回退对话，**不会恢复已修改的文件**。**作为训练数据提供**为可选项，开启后会将对话、模型推理、工具输入和结果、图片及对话基本信息发送到 Nahida 服务器。

## 从 Codex 或 Claude Code 连接 XXMI

1. 在**设置 → Nahida Agent → XXMI MCP 服务器**中启用服务器，选择权限并单击**应用**。服务器默认关闭，使用该令牌的所有客户端均获得相同的权限。
2. 单击**复制令牌**，在启动客户端的环境中设置 `NAHIDA_MCP_TOKEN`。请勿将令牌粘贴到项目文件或对话中。
3. 将复制的 [Codex 配置](https://developers.openai.com/codex/mcp/) 添加到 `~/.codex/config.toml`，或将 [Claude Code 配置](https://code.claude.com/docs/en/mcp) 合并到项目的 `.mcp.json`。重启客户端并调用 `xxmi_get_access` 检查权限。

请在同一台电脑上保持 Desktop 运行。默认地址为 `http://127.0.0.1:17842/mcp`。如果端口已占用，请修改端口并重新复制配置。应用更改会断开现有连接。重新生成令牌后，请更新环境变量并重启每个客户端。单击**刷新状态**可查看活动会话。每次请求都独立连接的客户端不会保留会话。

### 检查运行中的游戏

使用兼容的 DLL 启动游戏后，Desktop 会让浮层和 MCP 客户端共享现有的 GameLink 连接。调用 `xxmi_list_sessions`，将已连接游戏的 `session` 传给以下工具。重新连接后请重新获取 ID。`xxmi_get_session` 会返回 DLL 版本、图形 API 和支持的功能。

- **读取** · 使用 `xxmi_get_active_mods` 和 `xxmi_get_key_bindings` 检查模组和按键设置。使用 `filter` 搜索，并将 `next_offset` 作为下一页的 `offset`。修改前使用 `xxmi_get_variables` 和 `xxmi_get_toggle_locks` 检查当前状态。
- **控制** · `xxmi_set_variables` 可能会更改已保存的设置。请检查每个值及其 `matches`。`xxmi_set_toggle_lock` 同时影响子文件夹，持续到解除锁定或退出游戏。`xxmi_reload_config` 等待重新加载完成，然后可使用读取权限调用 `xxmi_get_diagnostics` 检查同一帧的诊断结果。超时后请先检查状态再重试。
- **截图** · `xxmi_capture_screen` 返回游戏窗口客户区的 PNG 图像。`region` 中的 `x`、`y`、`width` 和 `height` 以物理像素为单位。请先还原最小化的窗口。
