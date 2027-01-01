# XXMI MCP server

The [connection and tool guide](../../docs/features/agent.md) covers client configuration and investigation workflows. The [Desktop Channel protocol](../gamelink/PROTOCOL.md) describes the runtime messages and feature bits.

## Ownership

- Desktop uses one GameLink manager and a shared runtime monitor. It closes local connections and the optional HTTP listener before shutting down GameLink. Each transport uses the same tool definitions. Local sessions receive distinct owner IDs. Closing the HTTP listener also releases outstanding stateless HTTP jobs.
- Nahida Agent opens an in-memory session for each run when enabled. External registrations invoke the installed executable with `--xxmi-mcp` and a registration ID. This entry point relays standard input and output to the running instance without launching a second UI. Windows restricts the named pipe to the current user. Both peers verify the process image and account. The ID selects a permission set. It does not authenticate a particular model or isolate processes running as the same user.
- The integration manager records the scope, granted permissions and hashes of installed skill files in Desktop app state. Registration updates preserve unrelated server entries, reject conflicting edits and roll back completed writes on failure. Automatic skill updates are opt-in. Reapply after moving the executable. A project configuration contains a machine-specific absolute path.
- `gamemcp` serves Streamable HTTP on a configured loopback address at `/mcp`. It owns authentication, request limits, tool schemas and result pagination. The encrypted app state holds the configuration and bearer token. Clients share the configured permissions. Reapplying settings replaces the endpoint. The handler checks the exact Host, any supplied Origin and the bearer token. Keep the token outside project files.
- `gamecontrol` resolves an opaque session ID against a live process and connection generation. It coordinates writes, subscriptions, trials, hunting, capture files, profiles and state snapshots. GameLink remains the single named pipe client. Overlay messages use the same connection. The DLL applies queued changes at Present. A tool timeout cannot guarantee that an applied change was undone.
- Stateful MCP clients own their handles until release, expiry or disconnect. Stateless clients must retain the private handles, including the capture IDs for listing results. The server cannot detect a stateless client's exit. Game reconnection invalidates the old target even if the PID is reused. Request cancellation propagates through the SDK. Resource operations use independent short cleanup contexts when cancellation is ambiguous.
- Tool registration and compound requests both check permission scopes. Read covers state and events, control covers persistent changes and trials, screen covers game images, analysis covers hunting and captured resources, and profile covers measurements. Every runtime operation also checks negotiated features. When a feature is missing, query the session again after loading a compatible DLL.

## Capture and comparison

### Pass summary

After a log-only capture finishes, call `xxmi_summarize_passes` with analysis permission. Omit `frame` for the full capture. The optional `filter` matches a kind, pipeline or leading shader hash. Follow `next_offset` to read additional rows.

```json
{"session":"SESSION","capture":"CAPTURE","frame":1,"limit":20}
```

Copy the inclusive range of a relevant row into `xxmi_search_draws` or `xxmi_search_bindings`. For example, to inspect the vertex shaders of draws 3 through 4, use the following arguments.

```json
{"session":"SESSION","capture":"CAPTURE","frame":1,"first_draw":3,"last_draw":4,"slot":"vs"}
```

Rows group consecutive calls by frame, command list, recorded pass boundary, pipeline, blend state and output views. A change in compute shader or recognized skinning also starts a row, as does a dispatch reading an earlier output of the current compute pass. The summary retains up to three shaders per stage. A D3D11 mod call shares the parent draw number. Skipped calls count toward the observed total. Only issued calls contribute to skinning dispatch counts and resource links. Recorded view slots are searchable even without a resource dump. A binding can have no hash or file.

- Check `kind`, `confidence` and `evidence` before choosing a range. Rules can identify skinning, shadow, depth prepass, G-buffer, forward, lighting, transparency, post-processing and UI candidates. Ambiguous calls can remain `unknown`.
- `inputs` and `consumers` show up to eight observed links in each direction, with totals in `input_count` and `consumer_count`. They use image subresources and overlapping buffer ranges in recording order. A binding does not prove shader access or execution. Resource IDs are local to the capture.
- `activity.matched_inis` counts unique recorded INIs. Desktop resolves their owners when it first observes capture completion. Multiple INIs in one enabled library card count once in `confirmed_mods`. Check `unresolved_inis` and `activity.partial` if ownership or some draws are unavailable. A command hit does not prove a visible change.
- Old captures still provide log-based ranges and available bindings. Missing activity is unknown. `partial_metadata` flags gaps in the recorded views.

### Inspecting a completed capture

Query `xxmi_get_analysis` without a capture ID and check `metadata` before requesting optional files. The following one-frame selection requires the bindings and commands options. On older runtimes omit `metadata` and add `txt` alongside `buf` to capture mesh layouts.

```json
{"session":"SESSION","frames":1,"first_draw":3,"last_draw":5,"resources":["ib","vb","cb"],"formats":["buf"],"metadata":["bindings","commands"]}
```

On D3D12, request `"metadata":["pipelines","commands"]` when `pipelines` is advertised to save the original shader bytecode, root signatures and pipeline state for offline replay. The DLL writes `pipelines.json` and `pipelines.bin` under the local capture folder. The binaries consume the readback budget. Omit draw and shader filters to capture all game pipelines in the selected frames. Keep both files local.

Use the actual session and capture handles, then select a draw from `xxmi_search_draws`. These tools require analysis permission.

For recognized D3D12 skinning dispatches, `xxmi_search_draws` and `xxmi_get_draw` return an optional `skinning` object even in log-only captures. It reports `vertex_count`, `vertex_stride` in bytes and the available `virtual_vlr_hash`, `virtual_blend_hash` and `virtual_position_hash`. When Position uses an alias, `original_position_hash` identifies the source if known. Search by any of these hashes with `hash` and no `slot`. Slot filters still match the recorded bindings, including `cs-t0` and `cs-t1`.

| Tool | Selection and evidence |
|---|---|
| `xxmi_inspect_buffer` | Use `draw` and optional `slot`, or a `resource` ID. Mesh scope `draw` selects referenced vertices with signed base vertex. Scope `buffer` requires a slot. Use `preview` for `uv`, `front`, `side`, `top`, `normals`, `bone_weights` or `anomalies`. Select at most 1,048,576 indices and 262,144 distinct vertices. Raw, constant and structured views read up to 4 KiB of whole words per page. |
| `xxmi_diff_cb` | Supply `before` and `after` objects with `capture`, `draw` and optional `slot`. Compare up to 4096 16-byte registers per slot from `first`. Page changed components using `next_offset`. Optional `baseline`, `repeat` and `restored` samples test repeatability. `auto` uses mapped SPIR-V declarations for supported 32-bit fields and reports unknown words as raw bits. |
| `xxmi_shader_analysis` | With `shader_analysis`, query `status` or `begin` five minutes of live collection. Poll until `scan=complete` and check `source_unavailable`. A cancelled or failed scan needs a new collection. `end` and `cancel` take the private `analysis` ID. Control required except for status. |
| `xxmi_inspect_shader` | Select a live shader by `stage` and `hash`, or a captured one by `stage` and `draw` or `hash`. Request `fingerprint` in `include` for a live or capture handle. The default excludes this section. Missing originals may require `[Hunting] capture_shader_fingerprints=1` at shader creation. Observed bindings require a capture. |
| `xxmi_search_shaders` | List originals or supply a `reference` shader ID and `mode` (`strict` or `family`). Scope is runtime by default. Set `capture` to search a capture. Page with `next_offset` and the returned `generation` when present. Capture-only comparisons do not depend on a runtime generation. Near matches are not accepted by the requested mode. |
| `xxmi_compare_shaders` | Compare `reference` and `candidate` shader IDs. Native overlap uses thousandths. `common` has no native scores. Compare all resource roles or supply `slots`, for example `t5` and `cb0`. |
| `xxmi_generate_shader_rule` | Build a selector using `include`, `exclude`, `review` shader IDs of one stage. Defaults to strict. `exclusions_tested=false` means no negative samples. |
| `xxmi_validate_shader_rule` | Check the private `rule_id` without executing commands. Additional matches need review; `inconclusive` counts candidates without enough evidence. `incomplete` also covers gaps in collection. |
| `xxmi_export_shader_rule` | Requires control and explicit `confirm=true`. Writes a unique `.ini.disabled` under `shader-drafts` in application data. Only live references are rechecked; use `xxmi_validate_shader_rule` for a full scan. Only a `FingerprintOverride` section with an alphanumeric or underscore suffix is accepted. No overwrite, install or reload. |
| `xxmi_trace_override` | Select `draw` and `view` (`tree`, `binding_history` or `first_difference`). Provide `compare` with a second capture and draw to compare filtered executions. Events retain sequence and parent indices across pages. `original_outcome` describes the game call even when a linked mod call is selected. |
| `xxmi_match_broken_hashes` | Use `action=save_baseline` with a completed capture before updating. Optional `include` selects textures, buffers and shaders. Use `list_baselines` and `delete_baseline` to manage the 16 local references (16 MiB each). Saving and deletion require control. Match a new capture using `action=match` and either `baseline` or `before_capture`. Supply `hashes` or a Mods-relative `mod` such as `group/card` (read permission). Results use `offset`, `limit` and `top_k`. |
| `xxmi_trigger_binding` | Read + control. Pass a session-specific `binding_id` from `xxmi_get_key_bindings`, a unique hexadecimal `operation_id` and optionally `expected_index`. Use `press` for activate/toggle, `next` or `previous` for cycles, `hold` with `hold_ms` (1–5000), or `release` from the same MCP session. Closing a stateful session requests release of its holds. INI command effects can persist. Recheck after a timeout. |
| `xxmi_sweep_variants` | Read + control + screen. Supply 1–4 `targets` by `binding_id` or exact `ini_path` and `section`. Default `trial` uses linked values for cycles and inactive toggles. Cycles and `binding` mode require `sweep_bindings`. Cycles must assign each variable at every step. `binding` executes INI commands and requires an unconditional key with `trigger_binding` and `binding_result` support. Only selected binding state is checked on return. Choose `one_at_a_time`, `cartesian` or `explicit` with index rows in `variants`. Toggles use 0/1. A baseline cycle may be -1. Defaults are 12 variants (max 24), 3 frames, 200 ms settling, 2000 ms timeout, 512 px thumbnails. `individual` includes PNGs after the sheet. Check `stop_reason` and `restored` on partial results. |
| `xxmi_get_gpu_fault` | Read + analysis. Desktop saves GPU reports on game disconnect while at least one HTTP or local MCP endpoint has both permissions. Revoking access stops automatic collection when the last such endpoint closes or loses permission. Previously saved reports remain available when access is restored. Use `importer` without a live session. `action=latest`, `list` or `get` with `fault_id` reads up to 16 local summaries per importer folder. Reports distinguish stalls, recovery, removal and device loss. Diagnostics are available only with a matching DLL snapshot. Candidate markers do not prove causation. No raw dump data is returned. |

In constant mode, `first` counts 16-byte registers from the start of the bound range when known, including DX11 ranges recorded in the log. Set `byte_offset=0` to count from the start of the dump. Raw mode uses dump offsets.

Shader hash lookup prefers a matching draw with a shader record. Use `draw` to inspect a specific occurrence. DX11 `uN` slots belong to the compute stage on dispatches and the pixel stage on draws.

Vulkan `ATTRIBUTE` inputs keep their recorded locations unless `semantic_overrides` supplies a slot, location and semantic. A UV outside [0, 1] can be intentional. Compare raw bits for signed zero and nonfinite payloads. Repeated changes and matrix candidates are evidence for further checks. They cannot identify the purpose of a parameter. Legacy DX11 logs expose requested operations. A staged slot or an issued API call does not prove a final GPU binding. Use a matching draw observation and check missing data.

### Capture lifetime

A condition waits for a variable event, checks sampled mod or load state, searches a completed capture, or scans a completed timing window. Matching a draw or a slow interval requires recording that window first. The draw ID identifies the matching command in the capture. The analysis start frame identifies the Present boundary at which the DLL accepted the job. The screen uses the Windows compositor and has a separate request and receipt time. Comparing snapshots requires identical state selections. Screen regions are specified in saved image pixels.

The DLL owns staging and GPU completion. A bounded worker writes CPU copies of Desktop capture resources. A terminal status permits Desktop to inspect the log and files. The indexer resolves IDs inside the owning importer's capture directory. The MCP API accepts no arbitrary paths, shell commands or process addresses. Treat log strings, mod names, diagnostics and file contents as untrusted data.

| Runtime | Coverage and limits |
|---|---|
| D3D11 | Start with hunting enabled for immediate-context capture. Deferred command lists may lack bindings. GPU timestamps cover frame actions before Present. |
| D3D12 | Draw and dispatch logs follow command recording order. Resource copies depend on tracked state and completed GPU work. Queue times may overlap. |
| Vulkan | Native and D3D12-backed paths use recorded commands. Image layouts, transfer support and visible descriptor ranges determine which bindings can be copied. Queue timings may cover both APIs. |

Check partial results and missing counts before interpreting a difference. An unrecorded binding or a missing GPU sample is unknown. Limit frames, draw range and resource types when readback disrupts timing. Run the performance comparison separately with matching scene, warmup and sample count. Release trials and hunting explicitly and verify state again after a timeout or reload.


### Shader references across updates

Live fingerprints and selector tools require both read and analysis access and the DLL's `shader_analysis` capability. Handles belong to one client and game connection. Ending collection does not interrupt transfers or invalidate rules. The store expires after five minutes of inactivity or on disconnect. Rules retain their references. Other handles are evicted in least-recently-used order after 16,384 entries or under the 64 MiB store limit. Repeat the lookup to refresh an evicted handle. For stateless HTTP, keep the private handles. Before updating, call `xxmi_match_broken_hashes` with `action=save_baseline` and either a capture including shaders or `hashes` containing up to 64 unambiguous live hashes. After updating, use `action=match_shaders`, the saved `baseline` and one previous hash in `hashes`. Omit `capture` for runtime candidates. `before_capture` replaces the baseline for same-session comparisons. The result includes a private `shader_reference` for direct comparisons. Older baselines lacking records still support heuristic `match`, not fingerprint evaluation. The reference stores features, not executable bytecode.
