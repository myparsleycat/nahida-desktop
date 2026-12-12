# Nahida Agent

## Connect a model

1. Open [Settings → Nahida Agent](./settings#nahida-agent). Choose a provider and select a model or enter its ID.
2. Enter the API key or sign in with ChatGPT if supported. For a custom provider, check the protocol, endpoint and image support.
3. Use **Test connection**, then **Save**. Check the navigation rail for Nahida Agent.

## Review one mod

In [Mod Manager](./mod-manager/), right-click a mod and choose **Tools → Nahida Agent**. Check the mod name below the input. Opening the agent from the navigation rail targets all games’ Mods folders. **New chat** keeps the current scope.

> List the toggle keys in this mod’s INI files. Show the file and section for each key and leave the files unchanged.

Models with image input accept up to four images per message (5 MB each). Remove private information before sending images to your provider.

## Before allowing changes

[Back up the files](./backup) first. Review the target and the proposed action before choosing **Approve once** or **Reject**. Python and PowerShell scripts run with your Windows account permissions and can access files outside the mod folder. Enabled MCP tools run automatically.

**Revert to here** rewinds the conversation only. It does **not** restore edited files. **Share for training** is optional and sends the conversation, reasoning, tool inputs and results, images and session metadata to Nahida when you consent.
