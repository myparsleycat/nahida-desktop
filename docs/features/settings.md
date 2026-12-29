# Settings

Open `Settings` at the bottom of the navigation rail. The sections are listed on the left. The app version and `Check for updates` are at the bottom of the section list.

Most settings are saved as soon as they are changed. The proxy, the GitHub token, and the Nahida Agent settings are saved with their own `Save` buttons.

The `Mod` section is described in [Mod Settings](/features/mod-manager/settings). XXMI settings are on the XXMI page; see [Set Up XXMI](/others/set-up-xxmi).

## General {#general}

<Screenshot name="settings" alt="General settings for startup, background operation and display" />

### Application

| Setting | Default | Description |
|---|---|---|
| `Run at sign-in` | Off | Starts the app when you sign in to Windows. Shown only in the installed version. |
| `Elevated helper` | Off | Starts a separate helper with administrator rights for actions that need them. Windows shows a UAC prompt when the app starts. |
| `Run in background` | On | Keeps the app running in the background when all windows are closed. |
| `Click titlebar activity badges to open` | On | Clicking an activity badge in the title bar opens the related page. When off, badges can be used to drag the window. |
| `Mica backdrop` | On | Uses the Windows Mica effect for the window background. Changing it reopens the window. Shown only when Windows supports Mica. |
| `Blur effect` | On | Blurs the content behind menus, dialogs, toasts, and overlays. Turn it off if the interface is slow. |
| `Language` | Windows language | `한국어`, `English`, `日本語`, or `中文`. The default is the Windows display language if it is one of these, and English otherwise. |
| `Theme` | `System default` | `System default`, `Light`, or `Dark`. |
| `Start page` | `Mod Manager` | Opens when you start the app or reopen the main window. Agent requires a provider and model; Drive, Shared Drive, and Backup require sign-in. |
| `Log level` | `Warn` | The lowest level written to the log: `Trace`, `Debug`, `Info`, `Warn`, `Error`, or `Fatal`. |

[Persist Toggles](/features/mod-tools/persist-toggles) and `Toggle Viewer Auto Generate` require `Run in background` to stay enabled.

`UI scale` — Adjust the size of text and controls in the app windows.

[In-game overlay](./game-overlay) — Works only in Direct3D 11 games started from the built-in launcher with the Nahida 3DMigoto build.

### Sorting

| Setting | Default | Description |
|---|---|---|
| `Name sort policy` | `Natural sort + ignore spaces` | Controls how spaces and numbers are handled in name-sorted lists. |

- `Natural sort + ignore spaces`: Sorts numbers numerically (e.g., 2 before 10) while ignoring spaces.
- `Default natural sort`: Sorts numbers numerically while keeping spaces.

### Updates

| Setting | Default | Description |
|---|---|---|
| `Auto update` | `Automatic update` | How app updates are handled. |
| `Include pre-releases` | Off | Also offers GitHub pre-releases as app updates. Draft releases are excluded. |
| `Update status` | | Shows the current update state. `Download update` or `Install update` appears when an update is available or downloaded. |

The options of `Auto update` are:

- `Automatic update`: Checks for updates at startup and every hour, and downloads them automatically.
- `Update notifications`: Checks for updates automatically and downloads them only when you choose to.
- `Disabled`: Does not check for or download updates automatically.

`Check for updates` at the bottom of the section list checks right away.

## Mod {#mod}

See [Mod Settings](/features/mod-manager/settings).

## Drive {#drive}

Settings for [shared link imports](./shared-drive).

| Setting | Default | Description |
|---|---|---|
| `Auto-try passwords` | Off | Tries the saved passwords when a link that requires a password is resolved. |
| `Password list` | Empty | The passwords to try. Up to 10 can be saved. Click `Add` to add one. |

## Account {#account}

Shows the signed-in nahida.live account and lets you sign in, sign out, or open your account page.

## Transfer {#transfer}

Settings for the [Transfers](/features/transfers) page.

| Setting | Default | Description |
|---|---|---|
| `Download concurrency` | 32 | How many files are downloaded at the same time in drive transfers. The range is 16–64. |
| `Upload concurrency` | 8 | How many files are uploaded at the same time in drive transfers. The range is 4–16. |
| `Download bandwidth limit (MiB/s)` | 0 | The total download speed limit across all transfers. 0 is unlimited. The range is 0–1024. |
| `Open the transfer page when a transfer starts` | Off | Opens the Transfers page when a file transfer starts. |
| `Prevent sleep mode` | Off | Keeps Windows from sleeping while a transfer or sync is in progress. |

## Network {#network}

### Proxy

Routes all external requests made by the app through a proxy. When it is off, the app uses the Windows system proxy settings. Browsers, games, and scripts started by the app are not affected.

| Setting | Description |
|---|---|
| `Enable proxy` | Turns the proxy on or off. |
| `Type` | `HTTP`, `SOCKS5`, or `SOCKS5h` (resolves hostnames via the proxy). |
| `Host (without scheme)` | Proxy server address. |
| `Port` | Proxy port number. |
| `Username (optional)` | Proxy username (required when a password is set). |
| `Password (optional)` | Proxy password, if required. |

Click `Save` and restart the app for proxy changes to take effect.

### GitHub Token

Without a token, GitHub API requests are limited to 60 per hour per IP address. A personal access token raises the limit to 5,000 per hour. The app reads only public repositories, so a fine-grained token needs no extra permissions.

1. Click `Create a token on GitHub` and create a token.
2. Enter it in `Personal access token` and click `Save`.

The token is encrypted for the current Windows user. Click `Remove token` to delete it.

## Tools {#tools}

| Setting | Default | Description |
|---|---|---|
| `Mod fix notifications` (Wuwa Mod Fixer) | On | Automatically checks enabled Wuthering Waves mods and notifies you when a fix is available. Mod files stay unchanged. |
| `dHash fix notifications` (Wuwa Mod Fixer) | Off | Includes dHash conversion in automatic checks. Manual fix options stay unchanged. |
| `Update Notifications` (Wuwa Mod Fixer) | On | Shows a notification when a [Wuwa Mod Fixer](/features/mod-manager/mod-tools#fix) update is available. |

## Nahida Agent {#nahida-agent}

Sets up the model that [Nahida Agent](./agent) uses. Nahida Agent appears in the navigation rail after a provider and model are configured.

### LLM Provider

| Setting | Description |
|---|---|
| `Provider` | A built-in provider from the model list, or `Custom`. Providers with saved credentials are marked `Connected`. |
| `Model` | Select a model from the list or enter a model ID. |
| `Reasoning` | Reasoning level supported by the model. |
| `Run agent scripts without asking` | Runs Python and PowerShell scripts written by the agent without asking for approval each time. Scripts run with your Windows account permissions. |
| `API key` | Enter an API key, or sign in with ChatGPT where supported. |

With `Custom`, these settings are also shown. Built-in providers take them from the model list.

| Setting | Description |
|---|---|
| `Protocol` | `OpenAI Responses`, `OpenAI-compatible`, or `Anthropic Messages`. |
| `Endpoint` | The API base URL. |
| `Model accepts image input` | Sends attached images and screenshots returned by tools to the model. Turn it on only if the model supports image input. |
| `Context window`, `Maximum output tokens` | The model's token limits. |
| `Custom headers` | Extra headers sent with requests to the custom endpoint. |

`Test connection` sends a test request and shows the model and latency. Click `Save` to save the provider settings.

### MCP

Adds MCP servers whose tools the agent can use. Enabled MCP tools run automatically and may have permissions outside Nahida's file sandbox.

Click `Add server` and set `Transport`:

- `stdio`: Enter the `Executable`, `Arguments (one per line)`, and `Working directory`.
- `Streamable HTTP`: Enter the server URL.
- `Blender (built-in)`: Connects to the Blender MCP add-on through its local socket. Start the bridge server in the add-on's preferences in Blender first.

Add any required environment variables or headers, turn on `Enabled`, and click `Save`. You can verify the server with `Test connection`.

### Skills

Lists the built-in and user skills. Skills are loaded when the model requests them. `Open user skills folder` opens the folder for your own skills, and `Reload` reads it again.

## Advanced {#advanced}

Shows every stored setting as a key and value. Use `Search setting keys...` to filter by key, and the edit button to edit a value directly.

::: warning
Values entered here are saved as they are. A wrong value can change how the app behaves.
:::

The proxy and GitHub token are not listed here; change them in [Network](#network). Sensitive values such as passwords and tokens are masked.

## Report a Problem {#report-a-problem}

Sends a problem report to the developer.

| Item | Description |
|---|---|
| `Category` | `Desktop app problem`, `Nahida service problem`, or `XXMI library problem`. |
| `Details` | What went wrong and how to reproduce it (required). |
| `Attachments` | Attach images, videos, text files, zip archives, or a mod folder (requires nahida.live sign-in). |
| `Attach logs` | On by default. Anonymizes sensitive details such as your PC user name. |
