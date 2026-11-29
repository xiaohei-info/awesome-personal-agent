# Uninstall

Chinese version: [简体中文](uninstall.zh-CN.md)

1. **Keep your data (optional)**: if you want to keep data, first run `apa backup create`, or keep the export directory. The backup contains source credentials and intake keys in plaintext; keep it as sensitive data.
2. **Stop and remove the system service**: stop `apa serve` and remove the system service unit you registered (see `deploy/systemd/` for a sample).
3. **Uninstall the Agent plugin**: uninstall the APA plugin in the Agent you use, together with the standing instructions and hooks it wrote.
4. **Revoke credentials**: revoke all tokens and ext keys on the Web, or go straight to the next step, which deletes the data directory along with them.
5. **Delete the data directory**: delete it only after confirming nothing you still need is in it (default `~/.apa`, or the `APA_HOME` you set); it contains `ledger.db`, `sources/`, `webhook-keys/` and `backups/`.
6. **Credentials of external tools**: the credentials of the mail, calendar, code hosting and other tools used by source adapters are not in APA's data directory and are not affected; clean them up the way each tool does it.
7. Also remove the sites configured for APA in your reverse proxy or tunnel (samples in `deploy/`).

Uninstalling does not send content to any external system.
