package main

// Local settings page: http://127.0.0.1:47811/?t=<token>
// Bound to localhost only; every request needs the random token.

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"html/template"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"go.mau.fi/whatsmeow"
)

func uiToken() string {
	p := filepath.Join(dataDir, "ui-token")
	if b, err := os.ReadFile(p); err == nil && len(b) >= 32 {
		return strings.TrimSpace(string(b))
	}
	buf := make([]byte, 24)
	_, _ = rand.Read(buf)
	t := hex.EncodeToString(buf)
	_ = os.WriteFile(p, []byte(t), 0o600)
	return t
}

func settingsURL(tok string) string { return "http://" + lockAddr + "/?t=" + tok }

type groupRow struct {
	JID, Name string
	Members   int
	Count     int64
	Last      string
	Checked   bool
	lastTS    int64
}

var pageTmpl = template.Must(template.New("p").Parse(`<!doctype html>
<html lang="he" dir="rtl"><head><meta charset="utf-8"><title>סיכום ווטסאפ - הגדרות</title>
<style>
body{font-family:Segoe UI,Arial,sans-serif;max-width:860px;margin:24px auto;padding:0 16px;color:#222}
h1{font-size:22px} .box{background:#f5f7f8;border-radius:8px;padding:12px 16px;margin:12px 0}
table{border-collapse:collapse;width:100%} td,th{padding:6px 8px;border-bottom:1px solid #e3e3e3;text-align:right;font-size:14px}
th{background:#eef1f3;position:sticky;top:0} .muted{color:#777;font-size:13px}
button{font-size:16px;padding:8px 20px;border-radius:6px;border:0;background:#1f7a4d;color:#fff;cursor:pointer}
.ok{background:#e6f4ea;border-radius:8px;padding:10px 14px} input[type=search]{width:100%;padding:8px;font-size:15px;margin:6px 0}
</style></head><body>
<h1>סיכום ווטסאפ — מאילו קבוצות לקרוא</h1>
{{if .Saved}}<p class="ok">נשמר. {{.Saved}}</p>{{end}}
{{if not .Connected}}<p class="box">⚠️ הכלי לא מחובר לווטסאפ כרגע, לכן רשימת הקבוצות עשויה להיות חלקית.</p>{{end}}
<form method="post" action="/save">
<input type="hidden" name="t" value="{{.Token}}">
<div class="box">
<label><input type="checkbox" name="private" value="1" {{if .IncludePrivate}}checked{{end}}> לקרוא גם שיחות פרטיות (אחד על אחד)</label>
</div>
<p>סמן את הקבוצות שהכלי יקרא. הודעות מקבוצות שלא סומנו לא נשמרות ולא מסוכמות.
<span class="muted">({{len .Groups}} קבוצות; הפעילות היא מההודעות שכבר נשמרו במחשב)</span></p>
<p><button type="button" onclick="setAll(true)">סמן הכול</button> <button type="button" onclick="setAll(false)" style="background:#777">נקה הכול</button></p>
<input type="search" placeholder="חיפוש קבוצה..." oninput="filter(this.value)">
<table><tr><th></th><th>קבוצה</th><th>חברים</th><th>הודעות שמורות</th><th>הודעה אחרונה</th></tr>
{{range .Groups}}<tr class="g" data-n="{{.Name}}"><td><input type="checkbox" name="g" value="{{.JID}}" {{if .Checked}}checked{{end}}></td>
<td>{{.Name}}</td><td>{{.Members}}</td><td>{{.Count}}</td><td>{{.Last}}</td></tr>{{end}}
</table>
<p><button type="submit">שמירה</button></p>
</form>
<script>
function setAll(v){document.querySelectorAll('tr.g').forEach(r=>{if(r.style.display!=='none')r.querySelector('input').checked=v})}
function filter(q){document.querySelectorAll('tr.g').forEach(r=>{r.style.display=r.dataset.n.includes(q)?'':'none'})}
</script>
</body></html>`))

func startUI(ctx context.Context, ln net.Listener, cli *whatsmeow.Client, ms *msgStore) {
	tok := uiToken()
	authOK := func(r *http.Request) bool {
		t := r.URL.Query().Get("t")
		if t == "" {
			t = r.FormValue("t")
		}
		return subtle.ConstantTimeCompare([]byte(t), []byte(tok)) == 1
	}
	render := func(w http.ResponseWriter, saved string) {
		cfg := currentConfig()
		act, _ := ms.groupActivity()
		var rows []groupRow
		seen := map[string]bool{}
		if cli.IsConnected() {
			gctx, cancel := context.WithTimeout(ctx, 20*time.Second)
			groups, err := cli.GetJoinedGroups(gctx)
			cancel()
			if err == nil {
				for _, g := range groups {
					j := g.JID.String()
					seen[j] = true
					rows = append(rows, groupRow{JID: j, Name: g.Name, Members: len(g.Participants)})
				}
			}
		}
		for j := range act { // groups known only from stored messages
			if !seen[j] {
				rows = append(rows, groupRow{JID: j, Name: j})
			}
		}
		for i := range rows {
			a := act[rows[i].JID]
			rows[i].Count, rows[i].lastTS = a[0], a[1]
			if a[1] > 0 {
				rows[i].Last = time.Unix(a[1], 0).In(cfg.loc()).Format("02/01/06 15:04")
			}
			rows[i].Checked = !cfg.SelectionDone || contains(cfg.SelectedGroups, rows[i].JID)
		}
		sort.Slice(rows, func(a, b int) bool {
			if rows[a].lastTS != rows[b].lastTS {
				return rows[a].lastTS > rows[b].lastTS
			}
			return rows[a].Name < rows[b].Name
		})
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = pageTmpl.Execute(w, map[string]any{
			"Token": tok, "Groups": rows, "IncludePrivate": cfg.IncludePrivate || !cfg.SelectionDone,
			"Connected": cli.IsConnected(), "Saved": saved,
		})
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" || !authOK(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		render(w, "")
	})
	mux.HandleFunc("/save", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !authOK(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		_ = r.ParseForm()
		cfg := currentConfig()
		cfg.SelectionDone = true
		cfg.SelectedGroups = r.Form["g"]
		cfg.IncludePrivate = r.FormValue("private") == "1"
		if err := setConfig(cfg); err != nil {
			http.Error(w, "save failed: "+err.Error(), 500)
			return
		}
		n, _ := ms.dropUnselected(cfg)
		logf("settings: %d groups selected, private chats %v; removed %d stored messages of unselected chats", len(cfg.SelectedGroups), cfg.IncludePrivate, n)
		render(w, fmt.Sprintf("%d קבוצות נבחרו. נמחקו %d הודעות שמורות משיחות שלא נבחרו.", len(cfg.SelectedGroups), n))
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	_ = os.WriteFile(filepath.Join(dataDir, "settings-url.txt"), []byte(settingsURL(tok)+"\r\n"), 0o600)
	logf("settings page: %s", settingsURL(tok))
	go func() { _ = srv.Serve(ln) }()
}
