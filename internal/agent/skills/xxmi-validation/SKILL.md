---
name: xxmi-validation
description: Verify an XXMI mod change or regression through MCP snapshots, conditional capture, screen differences, draw comparisons and repeatable rollback checks.
---

# Verify a change against a baseline

Check the connected game and granted tools first. Record the symptom, suspected cause, one discriminating observation, expected outcome and rollback. Keep the same session, inputs, camera and state selections. Work within the user's authorized edit scope.

- Use `xxmi_collect` with session, active_mods, diagnostics, relevant variable names and optionally screen or a small region. Save state.snapshot. Retrieve the image through `xxmi_get_snapshot` with image=true. Screens may contain private information. Do not forward them outside the authorized workflow.
- For a conditional sample add e.g. `"when":{"kind":"variable","name":"$toggle","value":1},"wait_ms":15000`. For active_mod use the exact INI path. For diagnostic match text and severity. A draw condition needs when.draw and an analysis window with the same session. A frame_time condition needs a matching profile request. Draw and timing conditions are evaluated after the window closes. Treat the trigger, analysis start, relative draw frame and compositor image as separate observations.
- Test one reversible change via xxmi-runtime. For authorized file edits retain a recovery copy or diff and re-read the edit. End trials before reloading. Use `xxmi_reload_config` when applicable and check the resulting diagnostics. Repeat the same collection and compare IDs via `xxmi_compare_snapshots`. Check an unaffected region as a control. Motion, lighting and UI can change pixels independently.
- Use `xxmi_compare_draws` on matching before and after capture/draw pairs to verify bindings. Profile separately for performance claims. Check issues and partial data. An inconclusive capture cannot establish absence.
- Finish or cancel jobs, release subscriptions and restore temporary values and Hunting state. Report what changed, what remained stable and which claims still need real-game verification.
