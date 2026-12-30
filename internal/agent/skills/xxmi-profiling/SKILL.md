---
name: xxmi-profiling
description: Measure XXMI frame timing, investigate stutter and CPU or GPU bottlenecks, and compare mod performance with repeatable MCP profiles.
---

# Measure comparable frame intervals

Confirm profile access via `xxmi_get_access` and select a connected game via `xxmi_list_sessions`. If read access is enabled, check session details with `xxmi_get_session`. Keep camera, scene, resolution, frame cap, overlays and background load stable. Collect a baseline before changing one variable. Avoid screen capture, reload and Frame Analysis during timed intervals.

After a GPU incident, use `xxmi_get_gpu_fault` with the configured `importer` and read + analysis access, including after disconnect. Choose `latest`, `list` or `get` with `fault_id`. Report the API, time, source, reason and evidence. Treat candidate markers, DRED and checkpoints as clues. Distinguish a recovered stall from device loss. Missing data and disconnects alone cannot establish a GPU failure.

1. Call `xxmi_start_profile` with the connected session and e.g. `{"warmup":60,"frames":600,"spike_ms":33.333}`. Supply trial when testing a reversible toggle. Ensure the trial covers warmup and sampling.
2. Query `xxmi_get_profile` with profile and wait_ms up to 45000. Reuse the ID until terminal. Use view spikes to inspect outliers, frames to inspect distribution, metrics to check available scope samples. For early exit use `xxmi_finish_profile` with action stop to keep data or cancel to discard. Restore the trial after the measurement.
3. Repeat in both orders when practical. Use `xxmi_compare_profiles` with before and after IDs. Verify same_settings, sample counts and workload. Report mean, median, P95, P99, 1% low, spike rate and variation. Check the slowest intervals individually. Frame times measure Present spacing. Lower times and higher FPS are better.
4. Run separate matched detail=true profiles to investigate scope costs. thread_cpu estimates one presenting thread. CPU scopes may overlap and include waits. D3D11 GPU measurements cover sampled frame actions. D3D12 and Vulkan queues may overlap and arrive late. Compare sample counts, never sum overlapping intervals or treat absent measurements as zero.

For conditional evidence use `xxmi_collect` with when.kind=frame_time and a profile window including session, frames and spike_ms. Keep the window shorter than wait_ms. The match is evaluated after measurement.

## Intermittent D3D12 rendering faults

With profile access and the `render_diagnostics` session capability, call `xxmi_begin_diagnostics` **before** reproduction. Use `mode=failures` for preparation, Dispatch, skinning, Draw, fallback and queue failures. Choose `mode=dependencies` to include successful queue decisions. The default window is 30 seconds, with a maximum of 120 seconds. Recording is independent of hunting and frame analysis.

When starting during your variable trial, supply its `trial` ID. Use the private `diagnostics` handle for queries and termination even if a trial starts or ends during the recording.

Freeze the history with `xxmi_end_diagnostics` after reproduction. Pass the private `diagnostics` handle and session to `xxmi_get_diagnostic_summary`, `xxmi_list_diagnostic_events` or `xxmi_get_queue_dependencies`. Page each view with its own `next_after` as `after`. Check overwrite counts before drawing conclusions. A single failure can affect multiple stages. A submitted wait establishes ordering. GPU execution may still be pending. Results expire after five minutes, on replacement or on disconnect.
