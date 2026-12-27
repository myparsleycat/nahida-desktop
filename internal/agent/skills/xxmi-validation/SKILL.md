---
name: xxmi-validation
description: Verify an XXMI mod change or regression through MCP snapshots, conditional capture, screen differences, draw comparisons and repeatable rollback checks.
---

# Verify a change against a baseline

Check the connected game and granted tools first. Record the symptom, suspected cause, one discriminating observation, expected outcome and rollback. Keep the same session, inputs, camera and state selections. Work within the user's authorized edit scope.

- Use `xxmi_collect` with session, active_mods, diagnostics, relevant variable names and optionally screen or a small region. Save state.snapshot. Retrieve the image through `xxmi_get_snapshot` with image=true. Screens may contain private information. Do not forward them outside the authorized workflow.
- For `xxmi_sweep_variants`, select 1–4 `targets` by `binding_id` or exact `ini_path` and `section`. Default `trial` previews variable tuples for cycles and inactive toggles. Choose `binding` only when authorized to execute INI commands with potentially lasting effects. Keep the scene fixed. Request `strategy=one_at_a_time`, `cartesian` or `explicit` with `variants` rows. Check `restored` and `stop_reason` before using the numbered PNG sheet. Its indices follow target order, with -1 for an unmatched baseline.
- For a conditional sample add e.g. `"when":{"kind":"variable","name":"$toggle","value":1},"wait_ms":15000`. For active_mod use the exact INI path. For diagnostic match text and severity. A draw condition needs when.draw and an analysis window with the same session. A frame_time condition needs a matching profile request. Draw and timing conditions are evaluated after the window closes. Treat the trigger, analysis start, relative draw frame and compositor image as separate observations.
- Test one reversible change via xxmi-runtime. For authorized file edits retain a recovery copy or diff and re-read the edit. End trials before reloading. Use `xxmi_reload_config` when applicable and check the resulting diagnostics. Repeat the same collection and compare IDs via `xxmi_compare_snapshots`. Check an unaffected region as a control. Motion, lighting and UI can change pixels independently.
- Use `xxmi_compare_draws` on matching before and after capture/draw pairs to verify bindings. Profile separately for performance claims. Check issues and partial data. An inconclusive capture cannot establish absence.
- Compare matching CB windows with `xxmi_diff_cb`. Provide `before` and `after` objects with capture, draw and optional slot. For A/A/B/B/A supply the second A as `baseline`, the second B as `repeat` and the final A as `restored`. Check window scope, shader identity and raw bits. A repeated change cannot establish parameter semantics. Compare branches using `xxmi_trace_override` with `compare` set to the second capture and draw.
- Finish or cancel jobs, release subscriptions and restore temporary values and Hunting state. Report what changed, what remained stable and which claims still need real-game verification.
