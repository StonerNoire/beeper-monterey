# Beeper Monterey

Gets Beeper Desktop working on **Intel Macs with macOS 12 (Monterey)**: syncing, decrypting, sending and newer stickers.

It installs and opens the official Beeper 4.3.113, the last version that supports macOS 12, and fixes the problems around it. It never modifies Beeper itself.

> Unofficial. Not made or supported by Beeper or Automattic. So far it has only been tested on one Mac, so use it at your own risk.

## Install

1. Download **Beeper-Monterey.dmg** from the [latest release](../../releases/latest).
2. Quit Beeper if it's open.
3. Open the DMG and drag **Beeper Monterey** to Applications.
4. Right-click it there, choose **Open**, then **Open** again. You only do this the first time, because the app isn't signed with a paid Apple developer account.
5. From then on, open **Beeper Monterey** instead of Beeper.

## What it fixes

| Problem | Cause | What the app does |
|---|---|---|
| Beeper crashes when it opens | Newer versions need macOS 13 | Installs the official 4.3.113 from Beeper's server and blocks updates |
| The app is "damaged" or disappears | macOS runs a downloaded app from a temporary copy, and Beeper's offer to move itself can then delete the installed app | Checks Beeper's signature, then clears the download mark |
| No new messages, stuck on "waiting for decryption", can't send | A corrupted local database (`database disk image is malformed`) | Checks the database, and asks before repairing it. It backs up the original first |
| Newer stickers and media are grey boxes | They use a newer file encryption (`com.beeper.floe.v1`) that 4.3.113 can't read | Unlocks those files in the background, if you allow it |

**Don't re-sign Beeper with `codesign`.** It can no longer read its saved recovery code.

## Privacy

- The sticker helper asks before it does anything. It reads your Beeper login and the files' keys on your Mac, and sends the login only to Beeper's own server, to download those files.
- It opens Beeper's databases read-only, and never logs your login, keys or messages.
- Blocking updates adds one line to `/etc/hosts`, and your Mac asks for your password.
- **Never share a `Beeper-database-backup` folder.** It contains your private keys.

## Good to know

- 4.3.113 is an old version, so it gets no security updates, and Beeper could stop it working at any time.
- Some older messages may stay locked.
- If a newer Beeper already upgraded your data, the app stops without changing it.

## If it doesn't work

Open an issue with your macOS version and what this prints. Check it for personal details first:

```bash
tail -30 ~/Library/Logs/"Beeper Monterey.log"
```

Don't post your database backup, recovery code or chat screenshots.

## Undo it

Drag **Beeper Monterey** to the Trash. To allow updates again:

```bash
sudo sed -i.backup '/^0\.0\.0\.0 beeper-desktop\.download\.beeper\.com$/d' /etc/hosts
```

## Build it yourself

With [Go](https://go.dev/dl/) installed:

```bash
bash build.sh
```

- `app/launch`: what runs when you open the app
- `app/beeper-monterey-fix.sh`: installs Beeper and repairs the database
- `helper/`: checks the database and unlocks newer files

## Credits

Written with help from Claude (AI). The decryption code is from [mautrix-go](https://github.com/mautrix/go) (MPL 2.0), which includes FLOE code by Snowflake (Apache 2.0). Library licenses are in `licenses/`. Everything else is under the [MIT License](LICENSE).
