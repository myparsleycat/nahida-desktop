---
name: xxmi-frame-analysis
description: Use XXMI MCP Hunting and Frame Analysis to isolate a mesh or shader, select visited targets, and collect bounded logs, buffers and DDS images from a running game.
---

# Capture a specific render path

Check `xxmi_get_access`, the connected game in `xxmi_list_sessions`, and `xxmi_get_session`. Check `xxmi_get_hunting` and `xxmi_get_analysis` without a capture ID. If startup tracking is missing, report the need for hunting=1 before launch. A late enable may lack the D3D11 capture context.

For mesh and constant analysis, narrow the draw range and capture `resources=["vb","ib","cb"]` with `formats=["buf"]`. Check the supported `metadata` options in the analysis response. Request `bindings` for native buffer ranges and `commands` for evaluated branches when available. On older DLLs add `txt` for layout headers. Shader declarations require `[Hunting] capture_shader_fingerprints=1` before shader creation. Do not change startup settings without authorization.

- Match a known IB for geometry or VS/PS for a render pass. Query visited targets by kind and page. For authorized changes reserve `xxmi_hunt` with action begin, keep its private hunt ID, then enable if needed. Select a visited target by kind and target_id, or move with next and previous. Compare the same region via `xxmi_capture_screen` before and after isolation. Marking can create files or trigger configured actions. Use it only when requested.
- Clear diagnostic selection before capturing the normal rendering path. Call `xxmi_start_analysis` with session, any live hunt and trial IDs, and frames=1. Omit resources for a first log. For a known range add e.g. `{"first_draw":3,"last_draw":5,"resources":["ib","vb","texture"],"formats":["buf","dds"],"max_resources":24,"readback_mb":32}`. Draw bounds are one-based per frame. A shader filter restricts dumps, other draws can still appear in the log.
- Follow capture with `xxmi_get_analysis` and wait_ms up to 45000. Poll the same ID during recording or saving. If interrupted use `xxmi_cancel_analysis` and wait for final state. TXT expansion can greatly exceed readback size. Report partial results with missing count and detail.
- For an unfamiliar scene, call `xxmi_summarize_passes` on the completed log. Choose a range from the targets, leading shaders, activity and dependency evidence. Carry its `frame`, `first_draw` and `last_draw` into the next search.
- Use `xxmi_list_analysis_files` and xxmi-resource-analysis after completion. Leave captured user files intact. End any nested trial before `xxmi_hunt` action end. Verify restoration even after cancellation or an error.
