---
name: xxmi-resource-analysis
description: Trace XXMI Frame Analysis draws, shader and buffer bindings, texture hashes, DDS channels, dHash and texture fingerprints to diagnose rendering differences.
---

# Trace a resource to its draw

Use the XXMI MCP session and capture IDs from a completed analysis. Refresh `xxmi_list_captures` when needed. Keep IDs and hexadecimal hashes as strings, including leading zeroes. Use the exact names advertised by the client.

1. Filter `xxmi_search_draws` by the observed shader (16 hex digits), resource hash (8 digits), slot, index or vertex. Verify the pass, draw arguments, mesh range and inherited bindings with `xxmi_get_draw`. Match first index to local INI conditions. Check competing overrides and command order before attributing an effect.
2. Find the same binding with `xxmi_search_bindings` using the observed slot and file_format=dds. Use its resource ID in `xxmi_preview_texture`. Inspect RGB and individual channels at the same layer and mip. Use `xxmi_read_resource` for small byte ranges and interpret buffers only with known layout, stride, offset and format. Do not infer slot meaning from a different game.
3. For changed hashes rank candidates with reference and distance. Use `xxmi_fingerprint_distance` for comparable signatures. v1 sums absolute byte differences, dHash counts differing bits. Inspect `xxmi_compare_textures` for actual image differences. Similarity alone cannot identify a material. Runtime fingerprints need analyse_fingerprints=1 before texture load.
4. Compare matching calls via `xxmi_compare_draws`. Report missing data separately. D3D11 logging may start after a binding was established. D3D12 and Vulkan command recording order can differ from execution order. Vulkan descriptor layouts or transfer limitations can prevent a copy. Treat missing resources as unknown.

Use the xxmi-frame-analysis skill to capture a narrower range if evidence is incomplete.
