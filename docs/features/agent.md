# Nahida Agent

## Connect a model

1. Open [Settings → Nahida Agent](./settings#nahida-agent). Choose a provider and select a model or enter its ID.
2. Enter the API key, sign in with ChatGPT where supported, or connect a Claude subscription as described below. For a custom provider, check the protocol, endpoint and image support.
3. Use **Test connection**, then **Save**. Check the navigation rail for Nahida Agent.

### Claude subscription

Choose **Claude** as the provider and select **Sign in with Claude**. Complete the login in your browser, choose a model, then use **Test connection** and **Save**. Connection tests and conversations use your subscription allowance. The separate **Anthropic** provider uses an API key.

## Review one mod

In [Mod Manager](./mod-manager/), right-click a mod and choose **Tools → Nahida Agent**. Check the mod name below the input. Opening the agent from the navigation rail targets all games’ Mods folders. **New chat** keeps the current scope.

> List the toggle keys in this mod’s INI files. Show the file and section for each key and leave the files unchanged.

Models with image input accept up to four images per message (5 MB each). Remove private information before sending images to your provider.

## Before allowing changes

[Back up the files](./backup) first. Review the target and the proposed action before choosing **Approve once** or **Reject**. Python and PowerShell scripts run with your Windows account permissions and can access files outside the mod folder. Enabled MCP tools run automatically.

**Revert to here** rewinds the conversation only. It does **not** restore edited files. **Share for training** is optional and sends the conversation, reasoning, tool inputs and results, images and session metadata to Nahida when you consent.

## Connect an agent to XXMI

### Managed connections

In **Settings → Nahida Agent → XXMI agent integrations**, select Nahida Agent, Codex, Claude Code or Antigravity. Choose a user or project scope for external clients. Check the paths, select XXMI MCP, permissions and skills, then choose **Apply**. Keep Desktop running. Restart the external client and approve the project configuration if prompted. **Test connection** checks Desktop's endpoint. Refresh to see actual sessions.

[Antigravity](https://antigravity.google/docs/mcp/) stores `mcp_config.json` and the `skills` folder in `~/.gemini/config/` for the current user or in the project's `.agents/` folder. If Codex already manages the project's XXMI skills, enable only XXMI MCP for Antigravity. Both clients read `.agents/skills/`.

Desktop registers `xxmi` for the current user and `xxmi-project` for the project. Both servers can be active at the same time. To rename an existing `xxmi` project registration managed by Desktop, select the project, choose **Apply**, then restart Antigravity.

Nahida Agent includes all skills and connects in memory. Each external registration launches Desktop in stdio mode under the same Windows account with separate permissions. Project settings contain a local executable path and registration ID. Review them before sharing. If you have an existing `xxmi` entry, install just the skills.

The five core skills cover live diagnosis, capture, resource analysis, profiling and validation. Optional skills may require Blender or other tools. Automatic updates run at Desktop startup. **Apply** repairs missing files or a moved executable. **Unregister** preserves local edits. If the configuration cannot be read, **Forget integration** revokes access without editing files.

### Manual HTTP connection

1. In **Settings → Nahida Agent → Manual XXMI MCP server (HTTP)**, enable the server, choose permissions and select **Apply**. The server is off by default. Every client with the token gets the selected permissions.
2. Select **Copy token** and set `NAHIDA_MCP_TOKEN` in the environment that starts the client. Keep the token out of project files and chat.
3. Select **Copy Codex config** and merge the [Codex configuration](https://developers.openai.com/codex/mcp/) into `~/.codex/config.toml`, or select **Copy Claude Code config** and merge the [Claude Code configuration](https://code.claude.com/docs/en/mcp) into the project's `.mcp.json`.
4. Restart the client and call `xxmi_get_access` to check permissions.

Keep Desktop running on the same computer. The default endpoint is `http://127.0.0.1:17842/mcp`. If the port is busy, change it and copy the configuration again. Applying changes disconnects clients. After regenerating the token, update the environment and restart each client. **Refresh status** lists active sessions. Clients that send independent requests have no persistent session.

### Inspect a running game

Start a game with a compatible DLL. Desktop shares its existing GameLink connection with the overlay and MCP clients. Use `xxmi_list_sessions` and pass the connected game's `session` to the following tools. Refresh the ID after reconnecting. `xxmi_get_session` reports the DLL version, graphics API and capabilities.

- **Read** · Start with `xxmi_get_active_mods` and `xxmi_get_key_bindings`. Use `filter` to narrow the results and pass `next_offset` as `offset` for another page. Check `xxmi_get_variables` and `xxmi_get_toggle_locks` before changing state.
- **Control** · `xxmi_set_variables` can change saved settings. Check each returned value and `matches`. `xxmi_set_toggle_lock` affects a directory and its descendants until unlocked or the game exits. `xxmi_reload_config` waits for the reload. Check the same frame in `xxmi_get_diagnostics` with read access. After a timeout, check state before retrying.
- **Screen** · `xxmi_capture_screen` returns a PNG of the client area. Use `region` with `x`, `y`, `width` and `height` in physical pixels. Restore minimized windows before capture.

### Wait for events and try temporary changes

With **Read**, call `xxmi_subscribe` before an action. Set `session`, `kinds` and optionally `names` and a target `value` for variable changes. Omit the session for all connection events. With `xxmi_read_events`, pass the subscription handle and use each returned `cursor` as the next `after`. Set `wait_ms` up to 45000 and enable `collect` for a time window. Each subscription retains 256 events. Refresh state if `lost` is true. Active mods and key bindings are sampled every 500 ms and can miss short changes. Diagnostics refresh on reload. Call `xxmi_unsubscribe` when finished. Idle subscriptions expire after five minutes.

With **Control** and `variable_trials`, send `variables` and `duration_ms` (100–300000) to `xxmi_begin_trial`. Use the returned private `trial` and original session with `xxmi_end_trial`. Only one trial can run per game. The DLL keeps temporary values out of persistent saves. Later edits listed in `preserved` take precedence. A reload ends the trial. Expiry and Desktop disconnect are handled when rendering resumes. Stateless clients must keep handles private and explicitly release them. If restoration is unconfirmed, read the variables before another edit.

### Hunting and frame analysis

Allow hunting and rendering data collection. Start with `[Hunting] hunting=1` to track resources from startup. Check `xxmi_get_hunting` and `xxmi_get_analysis`. A missing D3D11 capture context requires a restart.

1. Send `action=begin` to `xxmi_hunt`. Keep the private `hunt` ID. List visited shaders with `kind=ps`, then use `select` with a `target_id` or use `next` and `previous`. Use `mode` for highlighting and `mark` for the configured shader dump.
2. Call `xxmi_start_analysis` with `hunt` and optionally `trial`. Omit `resources` for a log or choose `ib`, `vb`, `cb`, `texture`, `rt_uav` or `depth`. Filter dumps by `shader`, `first_draw` and `last_draw`. Limits are 60 frames, 4096 resource attempts and 512 MiB of readback. Files can take more space.
3. Pass `capture` to `xxmi_get_analysis`. After `xxmi_cancel_analysis`, wait for saving to finish too. Check `detail` for missing bindings or limits. Use `xxmi_list_analysis_files` after completion.
4. End the variable trial, then use `action=end` to restore hunting. Changes renew the two-minute reservation.

Set `analyse_directory` in the `[Hunting]` section of the importer's `d3dx.ini` to choose the parent folder for new captures. The default is `.\FrameAnalysis`. Relative paths start at the DLL folder. Use `.` to save beside the DLL or an absolute path to use another drive. Reload the configuration after editing it. Desktop checks the path against the setting at capture start. Older DLLs keep saving directly under the importer.

### Inspect captured draws

After `xxmi_get_analysis` reports a terminal phase, use `xxmi_list_captures`. Desktop keeps up to 16 results for 30 minutes from the start of each job while connected. Stateless clients supply their private IDs in `captures`. Removing access leaves the files in place.

For an unfamiliar frame, call `xxmi_summarize_passes` with the session and capture handles. Use `filter` to find a pass kind, pipeline or leading shader. The [pass summary](../../internal/gamemcp/README.md#pass-summary) includes the evidence behind each classification. Pass the selected row's `frame`, `first_draw` and `last_draw` to either search below. Both bounds are inclusive.

1. Use `xxmi_search_draws` with a 16-digit `shader`, an 8-digit resource `hash` or a `slot`. Preserve leading zeros. Use `index` or `vertex` for a position within the logged range. Read the call and its bindings with `xxmi_get_draw`. D3D11 tracks changes from the beginning of the log. Mod commands may identify an override without recording its bindings. D3D12 and Vulkan record command order, which can differ from GPU execution order.
2. Use `xxmi_search_bindings` with `file_format=dds` to find images. Supply a logged `reference` to rank similar bindings. Set `[Rendering] analyse_fingerprints=1` before loading textures for v1 fingerprints. `xxmi_fingerprint_distance` sums absolute differences across 64 bytes for v1 and counts different bits for dHash.
3. Pass the binding's `resource` with `session` and `capture` to `xxmi_read_resource` for up to 64 KiB or `xxmi_preview_texture` for an RGB or single-channel PNG. Select `mip` and `layer` within the DDS. `xxmi_compare_textures` compares `before` and `after` references. File samples can differ from runtime values because of view format, mip selection and later writes.

Narrow the capture if the log reaches 256 MiB, 50000 calls or 150000 bindings. DDS decoding supports 2D images up to 128 MiB and 16777216 base pixels. Desktop builds indices on demand and keeps the two most recently accessed indices.

### Inspect buffers, shaders and commands

Check `metadata` in `xxmi_get_analysis` before starting a capture. For a small draw range use `resources=["ib","vb","cb"]`, `formats=["buf"]` and `metadata=["bindings","commands"]` when supported. Otherwise omit `metadata` and include `txt` alongside `buf` for mesh layouts. Wait for the capture to finish and check missing resources.

- `xxmi_inspect_buffer` reads the vertices referenced by a draw. Set `preview="uv"` or `"front"` for a PNG. UV tiling can be intentional. Map Vulkan `ATTRIBUTE` locations only with a verified layout.
- `xxmi_diff_cb` compares `before` and `after` objects containing `capture`, `draw` and an optional slot such as `vs-cb0`. Add `baseline`, `repeat` and `restored` to check repeatability. Matrix candidates are estimates.
- `xxmi_inspect_shader` accepts a stage and a draw or 16-digit hash. Enable `[Hunting] capture_shader_fingerprints=1` before shader creation for signatures and declared resources.
- `xxmi_trace_override` shows the recorded branch results and execution order. Use `view="binding_history"` for a slot or `compare` with another capture and draw to find the first difference. Check observed bindings separately from command requests.
- Use `xxmi_match_broken_hashes` with `action="save_baseline"` before an update. After restarting, supply that `baseline` and a new `capture` with `action="match"`. Review the candidate evidence before editing an INI. A missing draw may simply be out of view.
- Use `xxmi_trigger_binding` with the current `binding_id` and a unique hexadecimal `operation_id`. Use `press` for toggles, `next` or `previous` for cycles, and `hold` with `hold_ms` (1–5000). Use `release` in the same session to end the hold early. Actions run INI commands and respect toggle locks.
- With read, control and screen access, `xxmi_sweep_variants` captures a numbered PNG comparison sheet. Supply `targets` in label order. Default `trial` previews variable values. `binding` runs INI commands whose other effects may persist. Check `restored` and `stop_reason`.
- After device loss, query `xxmi_get_gpu_fault` with the importer key, even after disconnect. Read and analysis access are required. `action="list"` shows retained incidents. A recovered stall or a candidate draw alone cannot establish the cause.

### Compare frame times

Enable profiling permission. Call `xxmi_start_profile` with the session, `warmup=60` and `frames=600`. Include the trial ID when testing temporary variables. Poll `xxmi_get_profile` with the returned ID. Use `view=spikes` for intervals above `spike_ms`, `frames` for all samples or `metrics` for costs. `xxmi_finish_profile` accepts `stop` or `cancel`. Repeat under the same conditions and use `xxmi_compare_profiles`. Check standard deviation, counts and settings before interpreting changes.

Samples measure Present intervals in ms. FPS is 1000 divided by the mean. Percentiles use nearest rank. 1% low is 1000 divided by the mean of the slowest 1% rounded up to whole samples. Standard deviation uses the population. `thread_cpu` estimates mean CPU time on one presenting thread. `detail` adds overhead. CPU scopes include waits and may overlap. GPU times cover available D3D11 frame actions or D3D12 and Vulkan queues. Missing timings are unknown. Detailed jobs allow eight extra Presents for GPU results. Collect the summary before changing scenes.

### Collect and compare snapshots

Use `xxmi_collect` with a connected session and the components you want to save. Omit `when` for an immediate snapshot. This example waits for a variable change. Replace the session and variable name.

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

- `active_mod` matches an exact INI path under `name` within the last 60 frames. `diagnostic` accepts a text filter in `name` and a severity in `level`. Both check current state unless `new_only` is true. Mod changes are sampled and brief activity may be missed.
- For `draw`, pass search fields in `when.draw` and include `analysis` with the same arguments as `xxmi_start_analysis`, including the session. The capture records the selected resources throughout the search window. A texture hash filters logged bindings. For `frame_time`, include `profile` with `session`, `frames` and `spike_ms`. Both conditions use the first match after the window closes. Choose a window shorter than `wait_ms` (up to 40000). Timeout requests cancellation. Check any returned job until terminal.
- Other selected jobs start after the match. The trigger, capture start, relative draw frame and window image times are separate observations. Later actions cannot recover a past frame. Inspect `issues` on partial results. A missing binding can make the search inconclusive. GPU readback can stall rendering. Resource files finish in the background.

Use `xxmi_get_snapshot` with `state.snapshot` and `image=true` to retrieve the PNG. Desktop retains the latest 12 snapshots for up to 15 minutes during the session. Edit files with the authorized editor, reload and repeat with the same selections. Pass the two IDs to `xxmi_compare_snapshots` to inspect variables, active INIs, diagnostics and pixel differences. Set `region` in saved image pixels. Use `xxmi_compare_draws` with two capture and draw ID pairs to check changed calls and slots. Restore trials and hunting after verification.
