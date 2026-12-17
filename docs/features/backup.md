# Backup and restore

[Sign in to nahida.live](./settings#account) and open **Backup**. Backups are stored on the server. You can also view and download them on the web.

## Make the first backup

1. Check **Backed-up folders**. Registered games' mod folders are included by default. Turn off folders you want to exclude and use **Add folder** for other directories.
2. Select **Back up now**. The app checks the files and skips uploading unchanged content.
3. Check the last result and **Backups of this PC**. Only file types accepted by the server are uploaded. Check the skipped count before relying on a backup.

If a folder is missing, reconnect the drive or exclude the folder before retrying. If a file cannot be read, check access to it and run the backup again.

## Schedule backups

Enable **Automatic backup** while the app is running. Choose every 6 or 12 hours, daily, or weekly. Enable the startup option to catch up on a missed run when you reopen the app.

**Back up on changes** waits 10 minutes after the last change and runs at most once an hour.

::: warning
**Backups to keep** applies to this PC (1–30). Older backups beyond the limit are deleted from the server. Manually deleting a backup cannot be undone.
:::

## Recover selected folders

1. In **Backups of this PC**, check the date and select **Restore**.
2. Select the folders to recover and choose an **empty folder** on your PC as the destination.
3. Start the restore and wait for completion. Each selected folder gets its own subfolder. Compare the recovered files with your current mods before copying anything back. The restore leaves existing files untouched.
