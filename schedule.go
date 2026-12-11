package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

type slotKind int

const (
	kindMorning slotKind = iota // first slot: everything since the previous day's last slot
	kindInterim                 // middle slots: new messages since the last summary, skipped if none
	kindDaily                   // last slot: the whole day (24h)
)

func (k slotKind) title() string {
	switch k {
	case kindMorning:
		return "☀️ סיכום בוקר"
	case kindDaily:
		return "🌙 סיכום יום"
	}
	return "🕑 עדכון"
}

type slot struct {
	At   time.Time
	Kind slotKind
}

// latestSlot returns the most recent slot at or before now.
func latestSlot(now time.Time, hours []int, loc *time.Location) slot {
	h := append([]int(nil), hours...)
	sort.Ints(h)
	now = now.In(loc)
	for day := 0; day < 3; day++ {
		d := now.AddDate(0, 0, -day)
		for i := len(h) - 1; i >= 0; i-- {
			t := time.Date(d.Year(), d.Month(), d.Day(), h[i], 0, 0, 0, loc)
			if !t.After(now) {
				return slot{At: t, Kind: kindFor(h[i], h)}
			}
		}
	}
	return slot{}
}

func kindFor(hour int, sorted []int) slotKind {
	switch hour {
	case sorted[0]:
		return kindMorning
	case sorted[len(sorted)-1]:
		return kindDaily
	}
	return kindInterim
}

// windowStart: where the summary window of slot s begins.
// lastEnd = end of the previous summary window (zero if none).
func windowStart(s slot, hours []int, lastEnd time.Time) time.Time {
	h := append([]int(nil), hours...)
	sort.Ints(h)
	switch s.Kind {
	case kindMorning:
		// since the previous day's last slot (e.g. 20:00 yesterday)
		y := s.At.AddDate(0, 0, -1)
		return time.Date(y.Year(), y.Month(), y.Day(), h[len(h)-1], 0, 0, 0, s.At.Location())
	case kindDaily:
		return s.At.Add(-24 * time.Hour)
	}
	// interim: since the last summary, but never more than 24h back
	floor := s.At.Add(-24 * time.Hour)
	if lastEnd.IsZero() || lastEnd.Before(floor) {
		// no history: assume the previous slot
		prev := s.At.Add(-2 * time.Hour)
		if lastEnd.IsZero() {
			return prev
		}
		return floor
	}
	return lastEnd
}

// nextSlot returns the first slot strictly after now.
func nextSlot(now time.Time, hours []int, loc *time.Location) time.Time {
	h := append([]int(nil), hours...)
	sort.Ints(h)
	now = now.In(loc)
	for day := 0; day < 2; day++ {
		d := now.AddDate(0, 0, day)
		for _, hr := range h {
			t := time.Date(d.Year(), d.Month(), d.Day(), hr, 0, 0, 0, loc)
			if t.After(now) {
				return t
			}
		}
	}
	return time.Time{}
}

// ---------- persisted state ----------

type schedState struct {
	LastSlot   time.Time `json:"last_slot"`
	LastSentAt time.Time `json:"last_sent_at"`
	LastResult string    `json:"last_result"`
	// auto-update
	LastUpdateCheck  time.Time `json:"last_update_check"`
	LastUpdateResult string    `json:"last_update_result"`
}

func statePath() string { return filepath.Join(dataDir, "state.json") }

func loadState() schedState {
	var s schedState
	b, err := os.ReadFile(statePath())
	if err == nil {
		_ = json.Unmarshal(b, &s)
	}
	return s
}

var stateMu sync.Mutex

// updateState loads the latest state, applies f and saves it, under a lock,
// so the scheduler and the updater never overwrite each other's fields.
func updateState(f func(s *schedState)) {
	stateMu.Lock()
	defer stateMu.Unlock()
	s := loadState()
	f(&s)
	saveState(s)
}

func saveState(s schedState) {
	b, _ := json.MarshalIndent(s, "", "  ")
	_ = os.WriteFile(statePath(), b, 0o600)
}
