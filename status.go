package main

// Status panel, buttons and the fault report of the settings page.

import (
	"bufio"
	"context"
	"encoding/base64"
	"fmt"
	"html/template"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/skip2/go-qrcode"
)

func statusData(cfg Config) map[string]any {
	s := app.snapshot()
	st := loadState()
	loc := cfg.loc()
	d := map[string]any{"Version": version, "Codex": cfg.usesCodex(), "Busy": s.busy}
	if s.qr != "" {
		if png, err := qrcode.Encode(s.qr, qrcode.Medium, 320); err == nil {
			d["QR"] = template.URL("data:image/png;base64," + base64.StdEncoding.EncodeToString(png))
		}
	}
	d["Connected"] = app.connected()
	switch {
	case s.aiCheck != "":
		d["AILine"] = s.aiCheck + " (נבדק " + s.aiCheckAt.In(loc).Format("15:04") + ")"
	case strings.HasPrefix(st.LastResult, "AI failed"):
		d["AILine"] = "⚠️ הסיכום האחרון נכשל ב-AI. לחץ 'בדיקת ה-AI'."
	default:
		d["AILine"] = "AI: לא נבדק מאז ההפעלה (אפשר ללחוץ 'בדיקת ה-AI')"
	}
	if st.LastSlot.IsZero() {
		d["LastSummary"] = "עדיין לא"
	} else {
		d["LastSummary"] = st.LastSlot.In(loc).Format("02/01 15:04") + " — " + resultHe(st.LastResult)
	}
	d["NextSummary"] = nextSlot(time.Now(), cfg.Slots, loc).Format("02/01 15:04")
	if st.LastUpdateResult == "" {
		d["UpdateLine"] = "עוד לא נבדק"
	} else {
		d["UpdateLine"] = st.LastUpdateCheck.In(loc).Format("02/01 15:04") + " " + st.LastUpdateResult
	}
	return d
}

func resultHe(r string) string {
	switch {
	case r == "sent":
		return "נשלח"
	case strings.HasPrefix(r, "skipped"):
		return "לא נשלח, לא היה חדש"
	case strings.HasPrefix(r, "AI failed"):
		return "ה-AI נכשל, נשלחה הודעת תקלה"
	case r == "":
		return "—"
	}
	return r
}

// startAction runs a button's action in the background and returns the message to show.
func startAction(ctx context.Context, ms *msgStore, a string) string {
	if b := app.snapshot().busy; b != "" {
		return "פעולה אחרת עדיין רצה (" + b + "). רענן את הדף בעוד דקה."
	}
	setBusy := func(s string) { app.set(func(x *appState) { x.busy = s }) }
	switch a {
	case "test":
		if !app.connected() {
			return "ווטסאפ לא מחובר, אי אפשר לשלוח עכשיו."
		}
		setBusy("סיכום בדיקה")
		go func() {
			defer setBusy("")
			now := time.Now()
			res := summarizeAndSend(ctx, currentConfig(), ms, kindInterim, now.Add(-6*time.Hour), now)
			if strings.HasPrefix(res, "skipped") {
				_ = sendToSelf(ctx, app.client(), "🧪 בדיקה: אין הודעות חדשות ב-6 השעות האחרונות, הכלי עובד.")
			}
		}()
		return "סיכום הבדיקה בדרך לצ'אט 'הודעה לעצמי' בווטסאפ (עד כמה דקות)."
	case "aicheck":
		setBusy("בדיקת AI")
		go func() { defer setBusy(""); checkAI(ctx) }()
		return "בודק את ה-AI. רענן את הדף בעוד חצי דקה."
	case "ailogin":
		cfg := currentConfig()
		if !cfg.usesCodex() {
			return "התחברות מחדש זמינה רק עם Codex."
		}
		setBusy("התחברות ל-AI")
		go func() {
			defer setBusy("")
			ctx2, cancel := context.WithTimeout(ctx, 10*time.Minute)
			defer cancel()
			cmd := exec.CommandContext(ctx2, aiExecutable("codex"), "login")
			hideWindow(cmd)
			out, err := cmd.CombinedOutput()
			logf("codex login: err=%v %s", err, lastLines(string(out), 2))
			checkAI(ctx)
		}()
		return "נפתח דפדפן: התחבר שם עם חשבון ה-ChatGPT שלך. אחרי ההתחברות רענן את הדף."
	case "update":
		setBusy("בדיקת עדכון")
		go func() { defer setBusy(""); runUpdate(ctx) }()
		return "בודק אם יש גרסה חדשה. רענן את הדף בעוד דקה."
	}
	return "פעולה לא מוכרת."
}

func checkAI(ctx context.Context) {
	_, err := runAI(ctx, currentConfig(), "ענה רק במילה אחת: תקין")
	res := "✅ ה-AI עובד"
	if err != nil {
		res = "⚠️ ה-AI לא עובד: " + fixStep(err)
		logf("AI check failed: %v", err)
	}
	app.set(func(a *appState) { a.aiCheck, a.aiCheckAt = res, time.Now() })
}

var reportTmpl = template.Must(template.New("r").Parse(`<!doctype html>
<html lang="he" dir="rtl"><head><meta charset="utf-8"><title>דוח תקלה</title>
<style>body{font-family:Segoe UI,Arial,sans-serif;max-width:860px;margin:24px auto;padding:0 16px}
textarea{width:100%;height:480px;font-family:Consolas,monospace;font-size:12px;direction:ltr}
button{font-size:16px;padding:8px 20px;border-radius:6px;border:0;background:#1f7a4d;color:#fff;cursor:pointer}</style></head><body>
<h1>דוח תקלה</h1>
<p>1. לחץ "העתקה". 2. פתח את ChatGPT והדבק. ChatGPT יסביר מה לעשות, צעד אחר צעד. 3. אם זה לא נפתר — שלח את אותו טקסט לשחר.</p>
<p><button onclick="navigator.clipboard.writeText(document.getElementById('r').value);this.textContent='הועתק ✓'">העתקה</button>
<a href="/?t={{.Token}}">חזרה</a></p>
<textarea id="r" readonly>{{.Report}}</textarea>
</body></html>`))

// faultReport: what ChatGPT (or Shahar) needs to diagnose a fault. No message
// content, no tokens.
func faultReport() string {
	cfg := currentConfig()
	s := app.snapshot()
	st := loadState()
	var b strings.Builder
	b.WriteString("I use a small Windows program, \"wa-digest\", that reads my WhatsApp as a linked device and sends me summaries in my own \"Message yourself\" chat, using Codex (ChatGPT) to summarize. Something is not working. Below are its status, the last log lines and the fault table from its guide. Explain to me in simple Hebrew, step by step, what to do. I am not technical.\n\n")
	fmt.Fprintf(&b, "== status (%s) ==\n", time.Now().Format("2006-01-02 15:04"))
	linked := s.cli != nil && s.cli.Store.ID != nil
	fmt.Fprintf(&b, "version: %s\nrunning since: %s\nlinked: %v\nconnected now: %v\nwaiting for QR scan: %v\nremoved by phone (logged out): %v\nundecryptable messages since start: %d\n",
		version, s.started.Format("2006-01-02 15:04"), linked, app.connected(), s.qr != "", s.loggedOut, s.undecryptable)
	aiFound := len(cfg.AICommand) > 0 && fileExists(aiExecutable(cfg.AICommand[0]))
	fmt.Fprintf(&b, "AI command: %s\nAI program found: %v\nlast AI check: %s\n", strings.Join(cfg.AICommand, " "), aiFound, s.aiCheck)
	fmt.Fprintf(&b, "last summary slot: %s, result: %s\nlast update check: %s, %s\n",
		st.LastSlot.Format("2006-01-02 15:04"), st.LastResult, st.LastUpdateCheck.Format("2006-01-02 15:04"), st.LastUpdateResult)
	fmt.Fprintf(&b, "groups chosen: %d, private chats: %v, retention days: %d\n", len(cfg.SelectedGroups), cfg.IncludePrivate || !cfg.SelectionDone, cfg.RetentionDays)
	if wd, err := os.Getwd(); err == nil {
		fmt.Fprintf(&b, "folder: %s\n", wd)
	}
	b.WriteString("\n== last log lines ==\n")
	for _, l := range tailLog(40) {
		if strings.Contains(l, "?t=") || strings.Contains(l, "members export") {
			continue // never the settings token; no group member details
		}
		b.WriteString(l + "\n")
	}
	b.WriteString("\n== fault table from the guide ==\n" + faultTable)
	return b.String()
}

func tailLog(n int) []string {
	f, err := os.Open(filepath.Join(dataDir, "wa-digest.log"))
	if err != nil {
		return []string{"(no log: " + err.Error() + ")"}
	}
	defer f.Close()
	var lines []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		lines = append(lines, sc.Text())
		if len(lines) > n {
			lines = lines[1:]
		}
	}
	return lines
}

// faultTable is the same table as in the Hebrew guide (fault → cause → what to do).
const faultTable = `1. Settings page shows a QR code / "removed by phone": the phone unlinked this computer (phone offline ~14 days, or someone removed it under Linked devices). Fix: phone → WhatsApp → Settings → Linked devices → Link a device → scan the QR on the settings page.
2. "WhatsApp not connected" for more than 10 minutes: no internet on the computer, or WhatsApp is down. Fix: check the computer's internet; restart the computer if needed.
3. Summary message says the AI login expired: Codex is signed out. Fix: settings page → "התחברות ל-AI (ChatGPT)" → sign in with the ChatGPT account in the browser.
4. Summary message says the AI quota is used up: the ChatGPT plan's Codex limit was reached. Fix: nothing; summaries return when the limit resets.
5. No summaries at all and the settings page does not open: the program is not running (computer restarted without logging in, or antivirus removed it). Fix: log in to Windows; if the page still does not open after 5 minutes, check the antivirus quarantine for wa-digest.exe and restore it, or ask Shahar.
6. Message "automatic update failed": nothing to do, the current version keeps working; if it repeats for several weeks, tell Shahar.
7. A warning from WhatsApp about unofficial apps or a block: stop, unlink the computer on the phone (Linked devices), and tell Shahar.
8. Anything else: copy this report and send it to Shahar. He can help remotely with Windows Quick Assist.
`
