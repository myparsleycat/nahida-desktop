# Nahida Agent

## 连接模型

1. 打开[设置 → Nahida Agent](./settings#nahida-agent)，选择提供方，再选择模型或输入模型 ID。
2. 输入 API 密钥，或在支持的提供商中使用 ChatGPT 登录。使用 Claude 订阅时，按下方步骤连接。使用自定义提供商时，请核对协议、端点和图片输入支持情况。
3. 点击**测试连接**，确认收到响应后保存。检查导航栏中是否出现 Nahida Agent。

### Claude 订阅

将提供商设为 **Claude**，然后选择**使用 Claude 登录**。在浏览器中登录订阅账号后，选择模型，依次点击**测试连接**和保存。连接测试和对话都会消耗订阅额度。**Anthropic** 提供商使用 API 密钥。

## 检查单个模组

在[模组管理器](./mod-manager/)中右键点击模组，选择**工具 → Nahida Agent**。确认输入框下方显示该模组的名称。从导航栏打开时，范围包括所有游戏的 Mods 文件夹。**新建对话**会保留当前范围。

> 请列出这个模组的 INI 文件中定义的切换按键，并标明每个按键所在的文件和配置节。请勿修改文件。

支持图片输入的模型每条消息最多可附加 4 张图片，每张不超过 5 MB。发送给提供方前，请移除图片中的个人信息。

## 批准修改前

先[备份文件](./backup)。收到批准请求时，核对目标和操作，再选择**批准一次**或**拒绝**。Python 和 PowerShell 脚本以当前 Windows 账号的权限运行，可以访问模组文件夹以外的文件。已启用的 MCP 工具会自动运行。

**回退到此消息**只会回退对话，**不会恢复已修改的文件**。**作为训练数据提供**为可选项，开启后会将对话、模型推理、工具输入和结果、图片及对话基本信息发送到 Nahida 服务器。

## 从代理连接 XXMI

### 代理集成

在**设置 → Nahida Agent → XXMI 代理集成**中选择 Nahida Agent、Codex、Claude Code 或 Antigravity。外部客户端可选择当前用户的所有项目或指定项目文件夹。确认路径，选择 XXMI MCP、权限和技能后单击**应用**。保持 Desktop 运行，重启外部客户端并按提示批准项目配置。连接测试用于检查 Desktop 响应，刷新状态可查看实际连接数。

[Antigravity](https://antigravity.google/docs/mcp/) 的 `mcp_config.json` 和 `skills` 文件夹保存在 `~/.gemini/config/`（当前用户的所有项目）或项目的 `.agents/` 目录中（仅当前项目）。Codex 和 Antigravity 共享项目的 `.agents/skills/` 目录。如果已通过 Codex 集成管理 XXMI 技能，只需为 Antigravity 启用 XXMI MCP。

Desktop 为当前用户注册的 MCP 服务器名为 `xxmi`，为项目注册的服务器名为 `xxmi-project`，两者可以同时使用。如果之前通过 Desktop 为项目注册了 `xxmi`，请选择该项目，单击**应用**，然后重启 Antigravity 以使用新名称。

内置代理直接在内存中连接。外部客户端通过同一 Windows 账户以标准输入输出模式启动 Desktop。每项集成都有独立权限。项目配置包含本地可执行文件路径和注册 ID，共享前请先检查。已有的 `xxmi` 配置会保留，也可以仅安装技能。

五项核心技能涵盖运行时诊断、帧捕获、资源分析、性能分析和修改验证。自动更新在 Desktop 启动时执行。单击**应用**可恢复缺失文件或修复启动路径。**取消注册**会保留修改过的文件。无法读取配置时，可选择**删除集成记录**以撤销权限并保留文件。

### 手动 HTTP 连接

1. 在**设置 → Nahida Agent → XXMI MCP 手动连接 (HTTP)**中启用服务器，选择权限并单击**应用**。服务器默认关闭，使用该令牌的所有客户端均获得相同的权限。
2. 单击**复制令牌**，在启动客户端的环境中设置 `NAHIDA_MCP_TOKEN`。请勿将令牌粘贴到项目文件或对话中。
3. 使用 [Codex](https://developers.openai.com/codex/mcp/) 时，单击**复制 Codex 配置**，将配置添加到 `~/.codex/config.toml`。使用 [Claude Code](https://code.claude.com/docs/en/mcp) 时，单击**复制 Claude Code 配置**，将配置合并到项目的 `.mcp.json`。
4. 重启客户端并调用 `xxmi_get_access` 检查权限。

请在同一台电脑上保持 Desktop 运行。默认地址为 `http://127.0.0.1:17842/mcp`。如果端口已占用，请修改端口并重新复制配置。应用更改会断开现有连接。重新生成令牌后，请更新环境变量并重启每个客户端。单击**刷新状态**可查看活动会话。每次请求都独立连接的客户端不会保留会话。

### 检查运行中的游戏

使用兼容的 DLL 启动游戏后，Desktop 会让浮层和 MCP 客户端共享现有的 GameLink 连接。调用 `xxmi_list_sessions`，将已连接游戏的 `session` 传给以下工具。重新连接后请重新获取 ID。`xxmi_get_session` 会返回 DLL 版本、图形 API 和支持的功能。

- **读取** · 使用 `xxmi_get_active_mods` 和 `xxmi_get_key_bindings` 检查模组和按键设置。使用 `filter` 搜索，并将 `next_offset` 作为下一页的 `offset`。修改前使用 `xxmi_get_variables` 和 `xxmi_get_toggle_locks` 检查当前状态。
- **控制** · `xxmi_set_variables` 可能会更改已保存的设置。请检查每个值及其 `matches`。`xxmi_set_toggle_lock` 同时影响子文件夹，持续到解除锁定或退出游戏。`xxmi_reload_config` 等待重新加载完成，然后可使用读取权限调用 `xxmi_get_diagnostics` 检查同一帧的诊断结果。超时后请先检查状态再重试。
- **截图** · `xxmi_capture_screen` 返回游戏窗口客户区的 PNG 图像。`region` 中的 `x`、`y`、`width` 和 `height` 以物理像素为单位。请先还原最小化的窗口。

### 等待事件和临时更改

使用**读取**权限在操作前调用 `xxmi_subscribe`。指定 `session` 和 `kinds`，可用 `names` 和目标 `value` 筛选变量更改。监听所有游戏的连接和断开事件时省略会话。将订阅 ID 传给 `xxmi_read_events`，并将返回的 `cursor` 作为下次请求的 `after`。`wait_ms` 最大为 45000，启用 `collect` 可收集指定时段内的事件。每个订阅保留最近 256 条事件。若 `lost` 为真，请重新查询状态。每 500 毫秒检查一次活动模组和按键绑定，可能遗漏短暂变化。诊断信息在重新加载时更新。完成后调用 `xxmi_unsubscribe` 取消订阅。5 分钟未读取的订阅会过期。

具备**控制**权限且支持 `variable_trials` 时，将 `variables` 和 `duration_ms`（100 至 300000）传给 `xxmi_begin_trial`。使用返回的私密 `trial` ID 和原会话调用 `xxmi_end_trial`。每个游戏同时只能运行一次试验。DLL 不会将临时值写入持久设置。`preserved` 中列出的后续更改会保留。重新加载配置会结束试验。渲染暂停期间发生的超时和 Desktop 断开连接会在恢复渲染时处理。无状态客户端需要妥善保管 ID 并主动释放资源。若无法确认恢复结果，请在下次更改前重新查询变量。

### 猎取与帧分析

允许控制猎取并收集渲染数据。要从启动时开始跟踪，请设置 `[Hunting] hunting=1`。使用 `xxmi_get_hunting` 和 `xxmi_get_analysis` 检查状态。缺少 D3D11 捕获上下文时需要重新启动游戏。

1. 向 `xxmi_hunt` 传入 `action=begin`，妥善保管返回的 `hunt` ID。通过 `kind=ps` 查看像素着色器，使用 `select` 和 `target_id` 选择目标，或通过 `next` 和 `previous` 切换。使用 `mode` 更改显示方式，使用 `mark` 按配置导出着色器。
2. 向 `xxmi_start_analysis` 传入 `hunt` 和正在使用的 `trial`。仅记录日志时省略 `resources`。可选择 `ib`、`vb`、`cb`、`texture`、`rt_uav` 或 `depth`，通过 `shader`、`first_draw` 和 `last_draw` 筛选。上限为 60 帧、4096 次资源收集尝试和 512 MiB 回读量。文件可能占用更多空间。
3. 向 `xxmi_get_analysis` 传入 `capture`。使用 `xxmi_cancel_analysis` 取消后仍需等待保存结束。通过 `detail` 检查缺少的绑定和超出限制的原因，使用 `xxmi_list_analysis_files` 查看结果。文件保留在导入器的捕获文件夹内。
4. 结束变量的临时更改，再使用 `action=end` 恢复猎取状态。每次操作都会将有效期重置为两分钟。

### 分析捕获的绘制调用

通过 `xxmi_get_analysis` 确认任务结束后，使用 `xxmi_list_captures` 查看列表。连接期间最多保留 16 条记录，每条记录从任务开始起保留 30 分钟。无状态客户端需在 `captures` 中传入保存的私有 ID。到期后文件仍会保留。

1. 使用 `xxmi_search_draws` 按 16 位 `shader`、8 位资源 `hash` 或 `slot` 搜索。保留前导零。`index` 和 `vertex` 可搜索记录范围内的位置。使用 `xxmi_get_draw` 查看调用和绑定。D3D11 跟踪日志开始后的状态更改。模组命令可能只记录覆盖项名称。D3D12 和 Vulkan 的记录顺序可能与 GPU 执行顺序不同。
2. 向 `xxmi_search_bindings` 传入 `file_format=dds` 查找图像。将日志中的指纹传入 `reference`，按相似度排序。要记录 v1 指纹，请在加载纹理之前设置 `[Rendering] analyse_fingerprints=1`。`xxmi_fingerprint_distance` 计算 v1 的 64 个字节的绝对差之和，或 dHash 的不同位数。
3. 传入 `session`、`capture` 和绑定的 `resource`。`xxmi_read_resource` 最多读取 64 KiB，`xxmi_preview_texture` 返回 RGB 或单通道 PNG。可以选择 DDS 内的 `mip` 和 `layer`。使用 `xxmi_compare_textures` 比较 `before` 和 `after`。视图格式、所选 mip 和后续写入可能使文件数据与运行时结果不同。

日志达到 256 MiB、调用达到 5 万次或绑定达到 15 万条时，请缩小捕获范围。支持不超过 128 MiB 且基础 mip 不超过 16,777,216 像素的 2D DDS 图像。Desktop 按需创建索引并保留最近使用的两个索引。

### 分析缓冲区、着色器与命令执行

捕获前检查 `xxmi_get_analysis` 返回的 `metadata`。如果支持，请缩小绘制范围并指定 `resources=["ib","vb","cb"]`、`formats=["buf"]` 和 `metadata=["bindings","commands"]`。使用旧版 DLL 时省略 `metadata`，同时选择 `buf` 和 `txt` 以记录网格布局。捕获结束后检查缺失的资源。

- `xxmi_inspect_buffer` 检查绘制引用的顶点。指定 `preview="uv"` 或 `"front"` 可获取 PNG。UV 超出范围可能是平铺所需。仅为 Vulkan 的 `ATTRIBUTE` 位置指定已确认的语义。
- `xxmi_diff_cb` 比较常量缓冲区。分别为 `before` 和 `after` 指定 `capture`、`draw`，必要时再指定 `vs-cb0` 等槽位。添加 `baseline`、`repeat` 和 `restored` 检查变化是否可复现。候选矩阵为推测结果。
- `xxmi_inspect_shader` 接受着色器阶段和绘制 ID 或 16 位哈希。要记录签名和资源声明，请在创建着色器前设置 `[Hunting] capture_shader_fingerprints=1`。
- `xxmi_trace_override` 显示记录的分支结果与执行顺序。使用 `view="binding_history"` 检查槽位历史，或在 `compare` 中指定另一次捕获和绘制以查找首处差异。请区分命令请求的绑定与实际观测到的绑定。
- 更新前，使用 `xxmi_match_broken_hashes` 的 `action="save_baseline"` 保存基准数据。重启后，在 `action="match"` 中指定已保存的 `baseline` 和新的 `capture`。画面外的资源可能未被记录，编辑 INI 前请核对候选项的匹配依据。
- 调用 `xxmi_trigger_binding` 时提供当前 `binding_id` 和唯一的十六进制 `operation_id`。切换使用 `press`，循环使用 `next` 或 `previous`，按住时使用 `hold` 并指定 `hold_ms`（1 至 5000 毫秒）。可在同一会话中使用 `release` 提前松开。操作会执行 INI 命令并遵守切换锁定。
- 具有读取、控制和屏幕权限时，使用 `xxmi_sweep_variants` 按 `targets` 顺序生成带编号的 PNG 对比图。默认 `trial` 只预览变量值。`binding` 执行 INI 命令，其他效果可能保留。检查 `restored` 和 `stop_reason`。
- GPU 设备丢失后，即使连接已断开，也可使用读取和分析权限向 `xxmi_get_gpu_fault` 提供导入器键进行查询。`action="list"` 列出保留的记录。仅凭已恢复的停顿或候选绘制调用无法确定原因。

### 比较帧时间

启用性能分析权限。调用 `xxmi_start_profile` 并指定会话、`warmup=60` 和 `frames=600`。测试临时变量时提供 trial ID。使用返回的 ID 调用 `xxmi_get_profile`。`view=spikes` 显示超过 `spike_ms` 的区间，`frames` 显示全部样本，`metrics` 显示各项开销。使用 `xxmi_finish_profile` 的 `stop` 结束测量或用 `cancel` 取消。以相同条件重复测量，再用 `xxmi_compare_profiles` 比较，并检查标准差、样本数和设置。

以毫秒测量 Present 间隔。FPS 是 1000 除以平均间隔。百分位按排名向上取整。1% Low 是 1000 除以最慢 1% 样本的平均间隔，样本数向上取整。标准差采用总体公式。`thread_cpu` 估算单个 Present 线程的平均 CPU 时间。`detail` 会增加开销。CPU 区间包含等待时间，可能重叠。GPU 时间仅涵盖可测量的 D3D11 帧操作或 D3D12 和 Vulkan 队列。缺失值表示未知。详细测量最多额外等待 8 次 Present 以获取 GPU 结果。切换场景前请获取摘要。

### 按条件收集并比较快照

向 `xxmi_collect` 传入已连接的会话和要保存的项目。省略 `when` 即可立即收集。以下示例等待变量变化，请替换会话和变量名。

```json
{
  "session": "SESSION",
  "when": { "kind": "variable", "name": "$toggle", "value": 1 },
  "wait_ms": 15000,
  "variables": ["$toggle"],
  "active_mods": true,
  "diagnostics": true,
  "screen": true
}
```

- `active_mod` 用 `name` 精确匹配最近 60 帧内活动的 INI 路径。`diagnostic` 用 `name` 筛选文本，用 `level` 指定严重程度。`new_only` 为真时两者都在变化后开始检查。定期采样可能遗漏短暂的活动。
- 使用 `draw` 时，在 `when.draw` 中指定搜索条件，在 `analysis` 中传入包含会话的 `xxmi_start_analysis` 参数。整个搜索区间都会保存选定的资源，纹理哈希用于筛选已记录的绑定。使用 `frame_time` 时，在 `profile` 中指定 `session`、`frames` 和 `spike_ms`。两者都在区间结束后使用首个匹配项。区间应短于 `wait_ms`（最大 40000）。超时会请求取消，仍需检查返回的任务直至结束。
- 其他任务在匹配后启动。触发时刻、捕获起始帧、相对帧和截图时间可能不同。无法恢复过去帧的画面。部分收集时检查 `issues` 和任务详情。绑定缺失时可能无法判断。GPU 回读可能导致渲染延迟。资源文件在后台保存。

向 `xxmi_get_snapshot` 传入 `state.snapshot` 和 `image=true` 可获取 PNG。连接期间最近 12 个快照最多保留 15 分钟。使用获准的编辑器修改文件，重新加载后按相同条件收集。将两个 ID 传入 `xxmi_compare_snapshots` 可比较变量、活动 INI、诊断和像素。`region` 使用已保存图片的像素坐标。向 `xxmi_compare_draws` 传入两组捕获 ID 与绘制 ID，可比较调用和槽位。验证后恢复临时变量与 Hunting 状态。
