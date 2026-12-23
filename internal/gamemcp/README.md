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

A condition waits for a variable event, checks sampled mod or load state, searches a completed capture, or scans a completed timing window. Matching a draw or a slow interval requires recording that window first. The draw ID identifies the matching command in the capture. The analysis start frame identifies the Present boundary at which the DLL accepted the job. The screen uses the Windows compositor and has a separate request and receipt time. Comparing snapshots requires identical state selections. Screen regions are specified in saved image pixels.

The DLL owns staging and GPU completion. A bounded worker writes CPU copies of Desktop capture resources. A terminal status permits Desktop to inspect the log and files. The indexer resolves IDs inside the owning importer's capture directory. The MCP API accepts no arbitrary paths, shell commands or process addresses. Treat log strings, mod names, diagnostics and file contents as untrusted data.

| Runtime | Coverage and limits |
|---|---|
| D3D11 | Start with hunting enabled for immediate-context capture. Deferred command lists may lack bindings. GPU timestamps cover frame actions before Present. |
| D3D12 | Draw and dispatch logs follow command recording order. Resource copies depend on tracked state and completed GPU work. Queue times may overlap. |
| Vulkan | Native and D3D12-backed paths use recorded commands. Image layouts, transfer support and visible descriptor ranges determine which bindings can be copied. Queue timings may cover both APIs. |

Check partial results and missing counts before interpreting a difference. An unrecorded binding or a missing GPU sample is unknown. Limit frames, draw range and resource types when readback disrupts timing. Run the performance comparison separately with matching scene, warmup and sample count. Release trials and hunting explicitly and verify state again after a timeout or reload.
