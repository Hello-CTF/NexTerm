# End-to-end encrypted accounts (Preview)

**English** | [中文](e2ee.md) · [Security](security.en.md) · [Back to README](../README_EN.md)

From version 2.1, an account on a self-hosted server can turn on end-to-end encryption. Its data is then encrypted with keys that only your approved devices hold, so the server stores the synced data but cannot read it.

> [!WARNING]
> This is a preview, and it is off by default. It has not been reviewed by outside cryptography experts. Try it with a test account first.
>
> If you lose the account key and all your devices, your data is gone. Nobody can restore it, not even whoever runs the server.

Accounts that do not turn it on stay as they are: the server operator can read their synced data, as described in [Security](security.en.md#what-sync-encryption-covers).

## Before you start

- **You need** NexTerm 2.1 or newer on the server and in the desktop, Android, iPhone or iPad app. Version 2.1 is at present available as a release candidate, which may contain undiscovered bugs:
  - Desktop and Android: set "Update channel" to RC under "Software update".
  - iPhone and iPad: there is no build of the release candidate at present. The feature reaches them with version 2.1 or newer from the App Store or TestFlight. **Until then, an iPhone or iPad on 2.0 stops syncing when its account is encrypted.** If you use one, wait, or try the feature with a test account.
  - Server: the install script installs the latest stable release by default, so add `--version` with the version of the release candidate from [Releases](https://github.com/Hello-CTF/NexTerm/releases).
- **Older apps** cannot sign in to an encrypted account. See [Updating from 2.0](#updating-from-20) for the order.
- **Not possible** in a browser, because a browser cannot keep the keys; on a server without accounts (`--auth off`); for an account that is managed by the platform the server runs on; and where the operator does not allow it.
- **On this device** the keys are stored with the app's data. Unless saved credentials are protected with a password (Settings → Credential protection), whoever can read the files of NexTerm can also read the keys. The app says so before you continue.

### Updating from 2.0

Update the server first, then every device, and turn on encryption only after that.

- **A device still on 2.0** stops syncing once the account is encrypted. It keeps its data and the changes it has not sent. Update NexTerm there and [get the device approved](#add-a-device); the changes then arrive in the account. For an iPhone or iPad there is no such update yet, see [above](#before-you-start).
- **A browser** cannot open the data of an encrypted account, whatever its version.
- **Other accounts** on the server are not affected.

### What the server can and cannot read

| | After the switch |
| --- | --- |
| No longer readable | Everything that syncs: hosts, credentials, snippets, AI settings, session records you sync, and the rest |
| Still visible | Account name; sign-in times and addresses; your devices; how many items you have, how large they are and when they change; the audit log |
| Passes through the server in readable form | Managed devices (names, metrics, alerts, and terminals and files relayed by the server) and terminals you share with registered users |

The sign-in password still reaches the server. It no longer opens your data, but whoever has it can sign in and manage the account, so keep using HTTPS. The server can also refuse service, hold back changes or delete data; encryption does not prevent that.

### What stops working

- **In the browser** you can only manage the account: password, two-factor authentication, sessions, devices, and administration for administrators. Terminals, files, the AI assistant, managed devices and shared terminals need the app.
- **On the server** the scheduled jobs, AI runs and watches of the account no longer run, and MCP access to the account ends.
- **Everywhere**, new preview links and replay links are refused for an encrypted account, also from the apps. Preview links end at the switch. Replay links made before the switch are encrypted and keep working until they expire. You can still list and revoke them: all of them on the account page in the browser, and in the app those of a record in the terminal history of that device.

### What was written before

The switch does not reach copies made earlier: backups and logs of the server, what AI providers received, and data on other devices. Change important passwords and keys after the switch.

What you created in the browser also stays on the server in readable form until you [move or delete it](#data-from-the-browser).

## The keys

| | What it does | If you lose it |
| --- | --- | --- |
| **Account key** (14 groups of 4 characters) | Adds a device when no other one is at hand, and resets a forgotten sign-in password | With an approved device: replace the account key. Without one: the data is gone |
| **Recovery key** (ordinary accounts only) | Resets a forgotten sign-in password of the ordinary account, in the browser. The account then gets a new data key: what the server had stored can no longer be opened, and only the copies on your devices remain | Change the sign-in password with "Change password" in the browser: that creates a new recovery key and voids the old one. A recovery key saved earlier stops working when encryption is turned on; turning encryption off gives you a new one |

The app shows each key only once and cannot show it again. Keep it away from your devices, for example in a password manager or on paper. Never type the account key on a website; NexTerm asks for it only in the app.

## Turn on

1. In the app, open Settings → Account and sync. In "End-to-end encryption", choose "Turn on end-to-end encryption…" and read what changes.
2. NexTerm checks the account. Items that this device cannot carry over are listed under "Items that would be lost"; nothing continues until you have ticked each one you give up.
3. Name the device if asked. NexTerm shows the account key: save it, then type three of its groups back.
4. Enter your sign-in password, and a two-factor code if the account uses one. NexTerm copies the account in encrypted form, compares the copy and then switches. After several wrong passwords the server makes you wait; the app says for how long.

Keep NexTerm open and in front while it copies. Until the switch the account is unchanged; you can stop, and continue later or "Cancel the attempt". If the answer of the server is lost, the app says that it is not known whether encryption is on and offers "Ask the server again".

At the switch all other sign-ins of the account end, and so do its MCP tokens and preview links.

## Add a device

Sign in on the new device and choose "Get this device approved". Then use one of these ways:

- **Short code**: choose "Use a short code" on the new device. On an approved device, choose "Approve a new device…" and pick the new one under "Waiting for approval". Type the 8-digit code of the new device there, then the 4-digit code it answers with on the new device.
- **QR code**: one of the two shows it, a phone or tablet scans it. Before you approve, compare the check characters on both devices. The desktop apps can show a code but not scan one.
- **Account key**: choose "Type the account key" when no approved device is at hand. Look at the device list first and continue only if you know every device in it. With the key alone, a new device cannot tell whether the server shows it an older state.

## Lost device

1. On another approved device, open "Your devices", choose "Remove…" and then "It is lost, was stolen, or I do not know it". NexTerm creates a new account key; save it. The old one stops working.
2. Remove every other device you do not know.
3. Change the sign-in password, and replace the passwords and keys of your hosts if someone could open the device. Your other devices stop syncing until you sign in again there with the new password; they keep the changes they have not sent.

The removed device gets no new data, but it keeps what it had already received. If it was your only device, add a new one with the account key first, then remove the lost one. For a device you still have, "I still have it and no longer use it" removes it and keeps the account key.

## Lost key or password

- **Account key lost, or seen by someone else**: on an approved device choose "Replace the account key…". "Check an account key…" tells whether a copy you kept is the current one.
- **Sign-in password forgotten**: in the app choose "Forgot your password?" at sign-in, then "Use the account key…". Your data does not change, and your devices stay approved. If the account key is lost too, replace it on an approved device that is still signed in, and then use the new one. An administrator cannot set a new password for you.
- **Account key and all devices lost**: the data cannot be recovered, not even by an administrator.

## Data from the browser

If you used NexTerm in the browser before, the server still holds that data in readable form: hosts, credentials, AI conversations, recordings and more. The switch does not delete it. In the app, open Settings → Account and sync → "Data from the browser" and choose "Look at the data on the server…".

- **Copy into the encrypted account**: hosts, groups, credentials, snippets, port forwarding rules, AI models, skills and memory, scheduled jobs, quick commands, templates, known hosts, and harmless preferences such as fonts and colors. If the account already has another version of an item, or you deleted it there, you choose. If the quick commands or layout templates on this device were changed later than those of the account, its entries go into the account too, and an entry that differs under the same name is kept twice, the one of this device with a number; otherwise entries that only this device has are not copied, and they are replaced here when the sync of preferences is switched on. Entries of these two lists that you removed earlier come back if they are still on the server. Taking the version of the server replaces the current one on all your devices, and that cannot be undone; only a quick command is added next to the existing one. The key of a known host that you deleted is trusted again only if you choose that and the window can show its fingerprint. If a list of the account is full, NexTerm names the entries that did not fit and leaves the list as it is: remove entries you no longer need and copy again, or give these up. An item that refers to something the account lacks, such as a host whose group was not copied, needs a decision until that is copied or given up, or until you leave the copy as it is, without what is missing.
  - **Only after you have looked**: hosts and connection templates that carry a command, such as a ProxyCommand or a startup command, are copied only after you have seen the command and approved it. The same goes for an address that a saved credential or key is sent to, for options that switch off a check or trust an own certificate authority, for status rules that offer to type keys, and for changed versions of the skills that NexTerm brings along. Known hosts that neither the account nor this device has are listed with address and fingerprint; check them before you approve trusting these keys.
  - **Not taken over**: as a precaution many settings are held back, because a manipulated server could have changed them. The window lists them by name; set the ones you want yourself in the app. The order of the status rules is not taken over either, nor are the automatic Enter, the text cleanup and the corrections of dictation.
  - **Limit**: a manipulated server can offer invented entries during a copy, and NexTerm cannot tell them from your own. Look through what arrived.
- **Save to a file**: AI conversations, session records, command and batch history, target sets and kept files. The file is a zip that is **not encrypted** and that NexTerm cannot import again. On Android it goes to Downloads/NexTerm, on iPhone and iPad to the NexTerm folder in the Files app; on a computer you choose the place. You can save everything again; NexTerm writes another file and never replaces an earlier one.
- **Lost with the deletion**: this can be neither copied nor saved. The window lists each kind with its number.
  - the browser's window layout, AI watches and AI run records
  - records and results of AI actions, and AI runs that were interrupted or wait for approval; these runs cannot go on
  - AI permissions, AI switches, and the settings for data masking, AI memory and voice input on the server; the server goes back to the defaults, and the settings in your apps do not change
  - watched inventories, unfinished uploads and transfers, settings and recording paths of old versions, and host names of replaced host keys

  If you turn encryption off later, the server starts with the stricter settings until you change them: where your AI permissions were stricter than the default, the assistant there only reads; where you had block rules of your own, it also refuses to read and to do anything else that one of them could have stopped, until you add a block rule or change the global AI permission mode; where data masking was on, AI requests are refused until you choose a model or turn masking off; where AI memory was partly or fully off, it is off. You change this in the AI settings of the browser. AI permissions that an app syncs replace the strict start, but only synced block rules end the refusal that stands for your deleted ones. If one host had a stricter AI permission mode than the others or than the default, AI on the server only reads until you choose the global mode in the browser; settings synced from an app do not end this, because they do not say which host it was. Once you have chosen it, hosts that had a mode of their own follow it too, until an app syncs a mode for them. If several servers share the database, the others keep the deleted AI settings in memory until they restart.
- **Give up**: what you do not want to keep, or what cannot be copied. You can take that back until you confirm the deletion.

Once every item has a decision, "Delete from the server…" shows the exact counts and asks for your password and, if the account uses one, a two-factor code. A confirmed deletion cannot be stopped from the app and goes on when you close it. What changed or arrived later stays, and you decide about it again.

**What stays on the server, readable by its operator**: which hosts and clusters you connected to (ids and checksums), bookkeeping of the AI run settings, and files that belong to no known account. As records also: signing keys and checksums of run evidence, how far sync was, ids and times of deleted items, notes that a replaced host key must not be deleted in your apps, and notes that AI settings start strict. The latter tell that you had stricter settings or block rules, not which. The server also deletes its second copy of the known hosts when it deletes the known hosts; if something remains in it, the window lists that too. The window lists all of it. A server of version 2.1.0-rc.0 deletes less; the window then shows more under what stays. Sign-in data, devices and their metrics, and the audit log stay because the account needs them. Backups, logs already written, remains in the database files and what AI providers received cannot be removed from the app.

## Turn off

1. In "Encrypted account", choose "Turn off end-to-end encryption…". The server, and whoever runs it, can then read all synced data again, and the browser works again for the account.
2. Save the recovery key and type two of its groups back. It replaces the account key, which no longer works once encryption is off.
3. Enter your sign-in password, and a two-factor code if the account uses one.

While the change runs, your devices can read the synced data but not change it. Each of your other devices asks you once to confirm the change before it syncs again. The server keeps the encrypted objects for 7 days, or until encryption is turned on again, and then deletes them.

If you cancel, the account stays encrypted, but the server may have kept the copy it received, which your sign-in password opens. If you do not trust the server, replace the account key, then change the sign-in password and the passwords and keys stored in the account.

## For server operators

- "Allow end-to-end encryption (Preview)" in the user management is on by default. Turning it off stops new accounts from using it; accounts that already do keep it.
- You cannot read or restore the synced data of an encrypted account. Resetting the user ends all sessions and clears the two-factor binding, and keeps the encrypted data. The user still needs the old password or the account key.
- Do not go back to a server version before 2.1 while accounts are encrypted. If you have to, do not reset the passwords of these accounts, and do not use them in the browser. Their apps stop syncing and continue after the next update to 2.1 or newer.
- After you restore a backup of the server, encrypted devices stop syncing and ask their users to confirm that a backup was restored.
