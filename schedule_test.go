package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var hours = []int{8, 10, 12, 14, 16, 18, 20}

func tz(t *testing.T) *time.Location {
	l, err := time.LoadLocation("Asia/Jerusalem")
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestLatestSlot(t *testing.T) {
	loc := tz(t)
	cases := []struct {
		now  string
		want string
		kind slotKind
	}{
		{"2026-12-11 08:00", "2026-12-11 08:00", kindMorning},
		{"2026-12-11 09:59", "2026-12-11 08:00", kindMorning},
		{"2026-12-11 13:30", "2026-12-11 12:00", kindInterim},
		{"2026-12-11 23:10", "2026-12-11 20:00", kindDaily},
		{"2026-12-12 07:59", "2026-12-11 20:00", kindDaily}, // before morning → yesterday's daily
	}
	for _, c := range cases {
		now, _ := time.ParseInLocation("2006-01-02 15:04", c.now, loc)
		s := latestSlot(now, hours, loc)
		if got := s.At.Format("2006-01-02 15:04"); got != c.want || s.Kind != c.kind {
			t.Errorf("now %s: got %s kind %d, want %s kind %d", c.now, got, s.Kind, c.want, c.kind)
		}
	}
}

func TestWindowStart(t *testing.T) {
	loc := tz(t)
	at := func(s string) time.Time { v, _ := time.ParseInLocation("2006-01-02 15:04", s, loc); return v }

	// 08:00 morning = since 20:00 yesterday
	if got := windowStart(slot{at("2026-12-11 08:00"), kindMorning}, hours, time.Time{}); !got.Equal(at("2026-12-10 20:00")) {
		t.Errorf("morning: %v", got)
	}
	// 20:00 daily = whole 24h
	if got := windowStart(slot{at("2026-12-11 20:00"), kindDaily}, hours, at("2026-12-11 18:00")); !got.Equal(at("2026-12-10 20:00")) {
		t.Errorf("daily: %v", got)
	}
	// interim = since the last summary (PC was off at 10:00 → 12:00 covers 08-12)
	if got := windowStart(slot{at("2026-12-11 12:00"), kindInterim}, hours, at("2026-12-11 08:00")); !got.Equal(at("2026-12-11 08:00")) {
		t.Errorf("interim: %v", got)
	}
	// interim with no history = previous 2h
	if got := windowStart(slot{at("2026-12-11 12:00"), kindInterim}, hours, time.Time{}); !got.Equal(at("2026-12-11 10:00")) {
		t.Errorf("interim no history: %v", got)
	}
	// interim after days off = capped at 24h
	if got := windowStart(slot{at("2026-12-11 12:00"), kindInterim}, hours, at("2026-12-01 20:00")); !got.Equal(at("2026-12-10 12:00")) {
		t.Errorf("interim capped: %v", got)
	}
}

func TestChatFilter(t *testing.T) {
	c := defaultConfig()
	if !c.allowed("123@g.us", "צוות מורים") {
		t.Error("empty include list should allow all")
	}
	if c.allowed("status@broadcast", "") || c.allowed("1@newsletter", "ערוץ") {
		t.Error("status and channels must never be included")
	}
	c.IncludeChats = []string{"צוות"}
	if !c.allowed("1@g.us", "צוות מורים ז'2") || c.allowed("2@g.us", "שכנים") {
		t.Error("include filter")
	}
	c.ExcludeChats = []string{"ז'2"}
	if c.allowed("1@g.us", "צוות מורים ז'2") {
		t.Error("exclude beats include")
	}
	// setup selection: only chosen groups; private chats by toggle
	s := defaultConfig()
	s.SelectionDone, s.SelectedGroups, s.IncludePrivate = true, []string{"1@g.us"}, false
	if !s.allowed("1@g.us", "") || s.allowed("2@g.us", "") || s.allowed("9725@s.whatsapp.net", "הורה") {
		t.Error("selection filter")
	}
	s.IncludePrivate = true
	if !s.allowed("9725@s.whatsapp.net", "הורה") {
		t.Error("private toggle")
	}
}

// TestOnlyOneSendPath: the program may call SendMessage exactly once, inside
// sendToSelf, and must never call read receipts / typing / online presence.
func TestOnlyOneSendPath(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	fset := token.NewFileSet()
	sendCalls := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, _ := os.ReadFile(f)
		node, err := parser.ParseFile(fset, f, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(node, func(n ast.Node) bool {
			fn, ok := n.(*ast.FuncDecl)
			if !ok {
				return true
			}
			ast.Inspect(fn, func(m ast.Node) bool {
				sel, ok := m.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				switch sel.Sel.Name {
				case "SendMessage":
					sendCalls++
					if fn.Name.Name != "sendToSelf" {
						t.Errorf("%s: SendMessage called outside sendToSelf (in %s)", f, fn.Name.Name)
					}
				case "MarkRead", "SendChatPresence", "PresenceAvailable", "SendMediaRetryReceipt", "RevokeMessage", "BuildRevoke", "BuildEdit":
					t.Errorf("%s: forbidden call %s in %s", f, sel.Sel.Name, fn.Name.Name)
				}
				return true
			})
			return false
		})
	}
	if sendCalls != 1 {
		t.Errorf("expected exactly 1 SendMessage call, found %d", sendCalls)
	}
}
