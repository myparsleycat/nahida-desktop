---
name: xxmi-resource-analysis
description: Trace XXMI Frame Analysis draws, shader and buffer bindings, texture hashes, DDS channels, dHash and texture fingerprints to diagnose rendering differences.
---

# Trace a resource to its draw

Use the XXMI MCP session and capture IDs from a completed analysis. Refresh `xxmi_list_captures` when needed. Keep IDs and hexadecimal hashes as strings, including leading zeroes. Use the exact names advertised by the client.

1. If the target is unknown, start with `xxmi_summarize_passes`. Verify inferred labels against the recorded bindings. Reuse the inclusive draw bounds and frame in either draw or binding search. Filter `xxmi_search_draws` by the observed shader (16 hex digits), resource hash (8 digits), slot, index or vertex. Verify the pass, draw arguments, mesh range and inherited bindings with `xxmi_get_draw`. Match first index to local INI conditions. Check competing overrides and command order before attributing an effect.
2. Find the same binding with `xxmi_search_bindings` using the observed slot and file_format=dds. Use its resource ID in `xxmi_preview_texture`. Inspect RGB and individual channels at the same layer and mip. Use `xxmi_read_resource` for small byte ranges and interpret buffers only with known layout, stride, offset and format. Do not infer slot meaning from a different game.
3. For changed hashes rank candidates with reference and distance. Use `xxmi_fingerprint_distance` for comparable signatures. v1 sums absolute byte differences, dHash counts differing bits. Inspect `xxmi_compare_textures` for actual image differences. Similarity alone cannot identify a material. Runtime fingerprints need analyse_fingerprints=1 before texture load.
4. Compare matching calls via `xxmi_compare_draws`. Report missing data separately. D3D11 logging may start after a binding was established. D3D12 and Vulkan command recording order can differ from execution order. Vulkan descriptor layouts or transfer limitations can prevent a copy. Treat missing resources as unknown.

- Inspect geometry with `xxmi_inspect_buffer` using the draw ID and optional slot. Use `scope=draw` for referenced vertices and `scope=buffer` for a single complete stream. Request `preview=uv` or `preview=front` only with confirmed semantics. Supply explicit Vulkan location mappings only with evidence. Check out-of-bounds counts and partial layouts. UV tiling alone is inconclusive.
- Use `xxmi_inspect_shader` with a stage and draw or hash. Keep declared resources separate from observed slots. Check `resource_slots` before mapping a Vulkan set and binding. Missing records limit inspection to observations. Shader records contain no shader code.
- Use `xxmi_trace_override` for recorded command order, conditions and `view=binding_history`. Treat requested or staged assignments as unconfirmed until checked against the draw. Related draws share an execution. Legacy logs can be incomplete.
- Before a patch, save a representative `xxmi_match_broken_hashes` baseline with permission. Match a new capture from the same importer and scene. Use `before_capture` instead for two live captures. Verify the top candidates against draws, previews and buffer layouts. Scores are heuristic. Missing, ambiguous or contaminated evidence cannot justify rewriting an INI.

Use the xxmi-frame-analysis skill to capture a narrower range if evidence is incomplete.

## Shader fingerprint rules

- Check read and analysis access and `shader_analysis` in `xxmi_get_session`. For a retained shader, omit capture and inspect by stage and hash. Explicitly include `fingerprint` for a live or captured shader ID. With control and approval, begin `xxmi_shader_analysis` to scan retained originals and observe new shaders. Poll for `scan=complete`, check `source_unavailable`, keep the private ID and end collection in cleanup. A missing source may require shader recreation or a restart with capture enabled. Never change startup settings without permission.
- Reuse `shader_id` in `xxmi_search_shaders` and `xxmi_compare_shaders`. Reuse `generation` when returned. Refresh after `STALE_SNAPSHOT` or `UNKNOWN_SHADER`. Verify additional matches against actual draws; unresolved slots and unavailable overlap scores are not zero. Do not infer material names from slot mappings.
- Start with strict `xxmi_generate_shader_rule`. Include confirmed variants of one stage, exclude similar passes and review other scenes. Check `exclusions_tested` and run `xxmi_validate_shader_rule`. Report `incomplete` and `inconclusive`; neither establishes absence. Only with explicit approval use `xxmi_export_shader_rule` and `confirm=true` to create a disabled selector draft. Installing or reloading a mod is a separate action.
- With approval save `xxmi_match_broken_hashes` baselines before updates using a capture with shaders or up to 64 live hashes. Use `action=match_shaders` with one old hash and the baseline to retrieve candidates and the stored reference. Confirm visually before proposing changes.
