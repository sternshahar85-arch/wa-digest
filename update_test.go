package main

import (
	"encoding/xml"
	"os"
	"strings"
	"testing"
	"time"
)

func TestNewer(t *testing.T) {
	cases := []struct {
		tag, cur string
		want     bool
	}{
		{"v0.2.1", "0.2.0", true}, {"v0.2.0", "0.2.0", false}, {"v0.1.9", "0.2.0", false},
		{"v1.0.0", "0.9.9", true}, {"v0.3.0", "0.2.0-dev", true}, {"v0.2.0", "0.2.0-dev", true}, {"v0.3.0-rc1", "0.3.0", false}, {"v0.3.0", "0.3.0-rc1", true},
	}
	for _, c := range cases {
		if got := newer(c.tag, c.cur); got != c.want {
			t.Errorf("newer(%q,%q)=%v want %v", c.tag, c.cur, got, c.want)
		}
	}
}

func TestNextSlot(t *testing.T) {
	loc := tz(t)
	h := []int{8, 10, 12, 14, 16, 18, 20}
	at := func(d, hh, mm int) time.Time { return time.Date(2026, 12, d, hh, mm, 0, 0, loc) }
	if got := nextSlot(at(11, 13, 7), h, loc); !got.Equal(at(11, 14, 0)) {
		t.Errorf("13:07 → %v", got)
	}
	if got := nextSlot(at(11, 21, 0), h, loc); !got.Equal(at(12, 8, 0)) {
		t.Errorf("21:00 → %v", got)
	}
	if got := nextSlot(at(11, 14, 0), h, loc); !got.Equal(at(11, 16, 0)) {
		t.Errorf("14:00 exactly → %v", got)
	}
}

func TestTaskXML(t *testing.T) {
	x := taskXML(`C:\Users\A & B\AppData\Local\wa-digest\wa-digest.exe`, `C:\Users\A & B\AppData\Local\wa-digest`)
	d := xml.NewDecoder(strings.NewReader(strings.Replace(x, `encoding="UTF-16"`, `encoding="UTF-8"`, 1)))
	for {
		if _, err := d.Token(); err != nil {
			if err.Error() != "EOF" {
				t.Fatalf("task XML not well formed: %v", err)
			}
			break
		}
	}
	for _, must := range []string{"<LogonTrigger>", "<Interval>PT5M</Interval>", "IgnoreNew", "--headless", "A &amp; B"} {
		if !strings.Contains(x, must) {
			t.Errorf("task XML lacks %q", must)
		}
	}
}

// Registers the task definition with the real Task Scheduler under a throwaway
// name and removes it again. Run with WA_TASK_REGISTER_TEST=1.
func TestTaskRegisterLive(t *testing.T) {
	if os.Getenv("WA_TASK_REGISTER_TEST") != "1" {
		t.Skip("set WA_TASK_REGISTER_TEST=1")
	}
	old := taskName
	taskName = "wa-digest-xmltest"
	defer func() { taskName = old }()
	if err := registerTask(`C:\Windows\System32\where.exe`, `C:\Windows\Temp`); err != nil {
		t.Fatal(err)
	}
	defer quiet("schtasks", "/Delete", "/TN", taskName, "/F")
	if err := quiet("schtasks", "/Query", "/TN", taskName); err != nil {
		t.Fatal(err)
	}
}
