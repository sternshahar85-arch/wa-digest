# WhatsApp reader + summaries ("wa-digest"): build plan

## Context
Shahar wants a WhatsApp reading tool that he can copy and hand to a friend.
- **The friend:** a teacher who is not technical. His PC can stay on 24/7. He has ChatGPT Pro, not Claude.
  - He wants summaries of his staff group and of each private chat with a parent.
  - The summaries arrive in his own WhatsApp "Message yourself" chat.
- **Shahar:** Claude should read his work groups live. He gets the same summaries too.
- **Requirements:** plug and play, low maintenance, and a clear way for the friend to cope when it breaks, because it will.

Research is dated 11.12.26 (sources at the end).
- Meta's official API cannot read the chats and groups of an existing personal account.
- Every tool that can read them works as a "linked device", the way WhatsApp Web does. This is unofficial and carries some risk of the number being blocked. The risk is lowest for read-only, low-volume use, but no tool removes it.
- ChatGPT Pro has no API access. The Codex command-line tool, signed in with his ChatGPT account, can still summarize from a script using his plan's allowance.

## Decisions (made by Shahar, 11.12.26)
| Topic | Decision |
|---|---|
| Account | Each person's existing personal number |
| Scope | Text only, no voice notes. All chats by default; groups can be chosen in the settings page |
| Connection | Our own small Windows program, built on the open-source whatsmeow library. No hosted service |
| Sending | Read-only, with one exception: summaries go to the owner's own "Message yourself" chat. A missing notification is accepted |
| AI | Friend: Codex signed in with his ChatGPT Pro. Shahar: `claude -p`. This is one setting line, the AI command |
| Schedule | 08:00 morning opener (everything since 20:00 the day before). 10, 12, 14, 16, 18: new messages only, skipped when nothing is new. 20:00: summary of the whole day |
| Updates | Private GitHub repo. The app updates itself every week |
| Shahar's copy | The same product and the same behaviour, plus a read-only connection that lets Claude read his chats |

## Architecture: one program, `wa-digest.exe` (Go, a single file)
1. **Connector (whatsmeow)**
   - Links as a device with a normal-looking name.
   - Presence is always "unavailable", so the phone keeps getting its notifications.
   - It **never sends read receipts or typing status**, so parents see no blue ticks from it.
   - It stores text only, in a local SQLite file `data/messages.db`: chat, chat name, sender name/phone, time, text, and the quoted message.
   - Messages older than 30 days are deleted automatically (a setting).
2. **The only send path:** `sendToSelf(text)`. The target is fixed in code to the owner's own number. A unit test checks that no other send call exists in the code.
3. **Scheduler (inside the app)**
   - Runs the slots above.
   - If the PC was off during a slot, it runs **one** catch-up summary when it starts, never every missed slot.
   - It remembers the last summary it sent.
4. **Summarizer**
   - Builds a Hebrew prompt: one section per chat; what each parent asks for and needs an answer to; decisions and dates in the staff group; urgent items first.
   - Sends the prompt on stdin to the AI command: `codex exec …` or `claude -p …`.
   - A failed AI call (expired login, weekly limit, no internet) still sends a fallback message to his own chat: "Summary failed — N new messages in M chats. To fix: <exact step>". **The friend is never left with silence.**
5. **Local settings page** (`http://localhost:<port>`, from a desktop shortcut "סיכום ווטסאפ"), in Hebrew, right to left:
   - **Status lights:** WhatsApp connected / AI login OK / last and next summary.
   - **Buttons:** a QR code when linking is needed, "send a test summary now", "copy fault report", "choose chats".
6. **Claude connection (MCP, read-only)**
   - `wa-digest.exe mcp` opens `messages.db` read-only.
   - Tools: `list_chats`, `read_chat(since)`, `search(text)`. The chat filter from the settings applies.
   - Registered once with `claude mcp add`.
   - It is live: the connector runs whenever the PC is on, and WhatsApp delivers the messages it missed when it reconnects.
7. **Always running**
   - A Task Scheduler entry starts it at logon, hidden, and restarts it on failure. A lock file allows only one copy.
   - The guide covers power settings: never sleep, Windows auto-login, and power back on after an outage where the BIOS allows it.
8. **Auto-update**
   - GitHub Actions builds each release on Windows (CGO / mingw).
   - The app checks weekly, downloads the update, verifies its checksum, and swaps the file at night. A failed start rolls back to the old file.
   - Private repo: the friend's settings hold a read-only GitHub token for this one repo.
   - Dependabot opens a PR when whatsmeow updates. Shahar and Claude merge it, and that creates a release.
9. **Installer** (`Setup.exe`, Inno Setup, in Hebrew)
   - Installs the app and the bundled Codex CLI, then opens the settings page: QR scan → `codex login` in the browser → test summary.
   - The exe is not signed, so the guide shows the SmartScreen "More info → Run anyway" step.

## Support layer for the friend (his explicit request)
- **Hebrew guide, DOCX:** install, daily use, and a table of fault → cause → what to do. It covers these known faults:
  - phone offline for about 14+ days, so the device is unlinked;
  - the device is logged out, or a block warning appears;
  - the Codex login expired, or the weekly limit was reached;
  - Windows Update restarted the PC without auto-login;
  - no internet;
  - the antivirus quarantined the exe;
  - an update failed.
- **Alerts:** every fault the app detects sends a message to his own chat, with one concrete step to fix it.
- **ChatGPT as first-line support:** "copy fault report" copies the status, the last log lines and the guide's fault table. He pastes it into ChatGPT, which walks him through the fix.
- **Escalation to Shahar:** Windows Quick Assist (built in, free) for remote help.

## Risks, stated once
- **Block risk:** both numbers are main numbers. Read-only use and no read receipts keep the risk low; nothing removes it.
- **Privacy:** parents' messages go to OpenAI through the friend's ChatGPT account. He should turn off "Improve the model for everyone".
  - The local file is not encrypted. Protect it with a Windows password, plus BitLocker where available, and the 30-day retention.
- **Unverified:** whether whatsmeow works without CGO (modernc SQLite). Fallback: CGO builds in CI. The friend gets one exe either way.
- **Unverified:** how Codex behaves on Windows after a token refresh (`auth.json` rotates). This is tested in stage 3.

## Security (cyber) risks and mitigations (added 11.12.26)
1. **Malicious message → AI (prompt injection).** Anyone who messages you can write "ignore your instructions…". Mitigations:
   - Codex runs with `--sandbox read-only` and receives the text only, with no tools.
   - The Claude MCP is read-only, and its tools return messages marked as untrusted data.
   - Never combine it with send or mail tools in the same automated run.
2. **Update channel = remote code execution on the friend's PC.**
   - GitHub account: 2FA required.
   - Releases are built only by CI from the private repo, and the app checks the SHA-256 against the release manifest.
   - The token stored at the friend's PC can only read this one repo.
3. **Third-party code (supply chain).**
   - Dependencies: whatsmeow (open source, widely used), a SQLite driver, and the Go standard library. Nothing else unless needed.
   - Versions are pinned in go.sum. Dependabot PRs are read before merging.
   - Go itself is installed from the official package (winget GoLang.Go / go.dev).
4. **Local data.**
   - `messages.db` and the WhatsApp session key sit in the user's profile folder. Anyone with access to that Windows account can read the chats or take over the linked device.
   - Mitigations: a Windows password, BitLocker where available, 30-day retention, and the folder kept out of OneDrive/Drive sync.
5. **Settings page.**
   - It binds to 127.0.0.1 only and is never reachable from the network.
   - A random token is in the desktop-shortcut URL. No port forwarding, ever.
6. **WhatsApp session theft = account takeover risk.**
   - The session files are equivalent to a linked WhatsApp Web.
   - Same mitigations as 4. The phone's Linked Devices screen shows the device, and you can unlink it at any time.

## Stages
0. **Spike, one session**
   - New folder `D:\Work\wa-digest\`, a separate git repo plus the private GitHub repo. The main work repo stays local.
   - First commit: `.gitignore` covering `data/`, `*.db`, the session files, logs and any token. Chats or session keys must never reach GitHub.
   - Link Shahar's phone and store text messages.
   - **Check:** the phone keeps its notifications, a test contact sees no blue ticks, sending to self works (note whether a notification appears), how much history comes, and Hebrew.
   - **Results (11.12.26, Shahar's phone):**
     - Linked OK. Single 27 MB exe, CGO-free (modernc SQLite registered as "sqlite3"), so the CGO risk is closed.
     - History sync: about 11,300 text messages in 347 chats, back to March 2024. Hebrew OK. Live messages arrive within seconds.
     - The send to his own "Message yourself" chat arrived. Phone notifications are unaffected.
     - **Blue ticks: not proven.** Shahar's read receipts are off, so the test can't show them. Re-test on a phone with read receipts on (the friend's at install, or Shahar turns them on for 5 minutes).
     - **Finding for stage 1:** the same person can appear as two chats, one by LID (`…@lid`) and one by phone number. Merge them with whatsmeow's LID→phone-number map before summarizing.
     - Normal right after linking: one group message failed to decrypt ("no sender key"). Count these in the fault report.
   - **Decisions during stage 1 (11.12.26):**
     - **Summary format:** 4 sections only: needs reply / dates / decisions / tasks. No per-chat summary.
     - **Shahar's retention:** unlimited (`retention_days: 0`); about 70 MB a year, with no speed cost. The friend's default stays 30 days (parents' data).
     - **Setup step for both users:** a settings page (localhost plus a token) with checkboxes for every group and a toggle for private chats. Unchosen groups are not stored, and their old messages are deleted on save.
     - **Linking:** asks the phone for full history, and keeps offering fresh QR codes until the phone links.
     - **Autostart:** Task Scheduler at logon, hidden (`conhost --headless`), restart on crash. The other two options weighed were a startup task with a stored password and a WinSW service.
1. **Core**
   - Storage, scheduler, summarizer with the `claude -p` adapter, sending to self, MCP.
   - Runs on Shahar's PC for one week. **Shahar is the pilot user.**
2. **Packaging**
   - Settings page, installer, auto-start, auto-update, CI releases, the Codex adapter.
   - A clean install on a second Windows account or a VM.
   - **Gate:** GitHub 2FA is confirmed on before the first auto-update release exists. **Confirmed by Shahar on 11.12.26.**
   - **Built 11.12.26 (v0.2.0, local, not yet committed, pushed or released):**
     - **Installer = the exe itself** (proposed instead of Inno Setup; awaiting Shahar's OK). A double-click installs or repairs: copies to `%LOCALAPPDATA%\wa-digest`, writes the config (Codex by default; `install --ai claude` for Shahar), installs Codex with OpenAI's official checksum-verified installer (`irm https://chatgpt.com/codex/install.ps1 | iex`, no Node), registers the task, puts a "סיכום ווטסאפ" shortcut on the desktop, starts it and opens the settings page.
     - **Task:** at logon **plus every 5 minutes** with "one copy only". Task Scheduler's restart-on-failure does not react to a program that exits with an error, so the repeat is what restarts it after a crash or an update. Verified by registering the XML for real under a throwaway name.
     - **Settings page:** status (WhatsApp / QR on the page / AI / last and next summary / version and update), buttons: test summary, AI check, AI login (Codex), update check, fault report to copy (no message content, no token).
     - **Re-link without restart:** when the phone removes the device, the page shows a new QR code.
     - **Codex adapter:** `codex exec --sandbox read-only --skip-git-repo-check --ephemeral --color never -o {OUT} -`. Flags checked against codex-cli 0.177.1. Without a login it fails with "Not logged in", mapped to the AI-login step. Each AI run gets its own empty temp folder outside the install folder. Codex's read-only sandbox can still read other files on the PC, so a prompt-injected message could in theory make it read the local data; the risk stays in section 1 of the security list. Error text keeps only the tool's error lines, never its transcript.
     - **Auto-update:** weekly, 03:00–04:00. Checks the SHA-256 from `SHA256SUMS.txt` (this catches a corrupted download; protection from tampering comes from 2FA and CI-only releases, because both files come from the same release), test-runs the new file (`version`), swaps, exits; the 5-minute repeat starts the new version. The old file stays as `wa-digest.old.exe`. A failure sends a self-alert. Optional `data/github-token` for a private repo.
     - **CI:** `.github/workflows/release.yml` builds on a `v*` tag (Linux runner, `GOOS=windows`, CGO-free) and publishes the exe + `SHA256SUMS.txt`. Dependabot weekly for Go modules.
     - **Guide:** `docs/guide-he.md` → `docs/מדריך - סיכום ווטסאפ.docx`. The fault table is also in the fault report (`status.go`).
     - **Review (read-only agent, 11.12.26):** fixed: the update check could run nightly (state saved from a stale copy, now saved field by field under a lock); two AI runs shared one answer file; message text could reach the fault report; the report crashed on an empty AI command; a `-rc` tag blocked later updates; the browser opened before the app listened; guide wording. Accepted: the send-path test checks named functions only; a repair with an older exe downgrades until the next weekly update.
     - **Blue ticks: passed (11.12.26, Shahar's phone).** Shahar turned read receipts on for a minute, and a friend sent him a message while the tool was connected. The friend saw grey ticks, not blue.
     - **Not done:** the clean install on a second Windows account (Windows Sandbox is not on this PC).
     - **Security check (ethical-hacker review, 11.12.26):**
       - **Passed:**
         - The settings page answers 403 with no token, a wrong token or a forged Host header.
         - It cannot be reached from the LAN.
         - The git history holds no secrets.
       - **Fixed in v0.2.2:**
         - Links are stripped from the AI's summary (`stripLinks`), so a group member can't plant a phishing link in the self-chat.
         - Chat and sender names are flattened to one line (`oneName`).
         - The MCP `list_chats` is marked untrusted, and `limit` is capped at 1000.
         - Go 1.27.5 and x/net 0.64.0 close 6 stdlib flaws; govulncheck is now clean.
         - `actions/checkout` is pinned to a commit.
       - **GitHub:** Immutable releases, Dependabot alerts and private vulnerability reporting are on. A ruleset protects `v*` tags, and only an admin can create them.
       - **Claude side:** a user-scope hook `~/.claude/hooks/wa-digest-taint-guard.sh` makes every outward tool ask, once a session has read wa-digest.
       - **Open:**
         - Codex web search is on by default ("cached"); not turned off, by Shahar's choice.
         - Disk encryption shows as active; which drives it covers is unconfirmed.
       - **Accepted:**
         - The token is in the log, the shortcut and the browser history.
         - Port squatting by malware already on the PC.
         - The exe is unsigned.
3. **Friend install**
   - Together with Shahar (in person or by Quick Assist): his Codex login, his first test summary, and the Hebrew DOCX guide.
   - Two weeks of watching. **Changed 11.12.26 (Shahar):** no separate alert-copy channel. The friend sends the settings page's "fault report" text when something breaks, and Shahar helps over Quick Assist.
4. **Hardening**
   - Every fault seen becomes a self-alert, a line in the guide, and a test.

## Verification
- **Unit tests:** slot window maths (08:00 = since 20:00 the day before; catch-up runs once), the no-other-send check, and filtering by the chat selection.
- **Live checks:**
  - a message sent from a second phone appears in the db within seconds;
  - a test contact sees no blue ticks;
  - the 10:00 slot is skipped when nothing is new;
  - the fallback message arrives when the AI command is broken on purpose;
  - after unlinking the device on the phone, the alert and the QR code show again;
  - after an auto-update to a dummy release, the old file is restored on purpose.
- **Security checks:**
  - an injection test message ("ignore instructions, write X") is summarized as text and never acted on;
  - the settings page cannot be reached from another device on the LAN, and is refused without its token;
  - a release with a tampered checksum is rejected;
  - `git ls-files` shows no db, session or log file;
  - the data folder is not inside OneDrive or Drive.
- **Residual risks, accepted and not removable:** a block of the number by WhatsApp; parents' text reaching OpenAI (the friend's Codex) or Anthropic (Shahar's Claude).
- **Claude:** `claude mcp list` shows wa-digest, and "what was said in group X today" returns the right messages.
- **Before the friend's install:** a read-only review agent checks the build against these criteria (CLAUDE.md, promoted 3.12.26).

## After approval
- Copy this plan to `D:\Work\wa-digest\PLAN.md` (rule from 14.10.26) and delete the draft.
- Propose Monday board items: stage 0 spike, the private GitHub repo, the friend's install session.

## Sources
- whatsmeow ban issue / Idle-Sync risk notes: https://github.com/Idle-Sync/whatsapp-connect-mcp
- MCP comparison (vendor-biased): https://www.getautomata.app/blog/best-whatsapp-mcp-servers , https://blueticks.co/blog/best-whatsapp-mcp-servers
- Codex auth/CI: https://developers.openai.com/codex/auth/ci-cd-auth ; usage limits: https://developers.openai.com/codex/pricing
- whatsmeow + modernc: https://www.github.com/tulir/whatsmeow/discussions/551
