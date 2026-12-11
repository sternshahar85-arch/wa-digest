package main

// Auto-update from GitHub releases.
//
// Once a week, at night, the app asks GitHub for the latest release. If it is
// newer than this build it downloads wa-digest.exe and SHA256SUMS.txt, checks
// the hash, test-runs the new file ("version"), then swaps the files and exits.
// The scheduled task (5-minute repeat trigger) starts the new version.
// The previous file stays as wa-digest.old.exe for a manual rollback.
//
// Private repo: put a read-only token for this one repo in data/github-token.
// Public repo: no token is needed.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const updateRepo = "sternshahar85-arch/wa-digest"

type ghRelease struct {
	Tag    string `json:"tag_name"`
	Assets []struct {
		Name string `json:"name"`
		URL  string `json:"url"` // API url; download with Accept: application/octet-stream
	} `json:"assets"`
}

func ghGet(ctx context.Context, url, accept string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("User-Agent", "wa-digest/"+version)
	if b, err := os.ReadFile(filepath.Join(dataDir, "github-token")); err == nil {
		if t := strings.TrimSpace(string(b)); t != "" {
			req.Header.Set("Authorization", "Bearer "+t)
		}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != 200 {
		resp.Body.Close()
		return nil, fmt.Errorf("GitHub answered %s for %s", resp.Status, url)
	}
	return resp, nil
}

// newer reports whether tag (v1.2.3) is newer than cur (1.2.0).
func newer(tag, cur string) bool {
	// v1.2.3-rc1 / 1.2.3-dev count as lower than 1.2.3
	parse := func(s string) ([3]int, bool) {
		s = strings.TrimPrefix(strings.TrimSpace(s), "v")
		pre := strings.Contains(s, "-")
		var v [3]int
		for i, p := range strings.SplitN(strings.SplitN(s, "-", 2)[0], ".", 3) {
			v[i], _ = strconv.Atoi(p)
		}
		return v, pre
	}
	a, aPre := parse(tag)
	b, bPre := parse(cur)
	for i := 0; i < 3; i++ {
		if a[i] != b[i] {
			return a[i] > b[i]
		}
	}
	return bPre && !aPre
}

// checkUpdate downloads and installs a newer release. It returns a short
// result; installed=true means the caller should exit so the new file starts.
func checkUpdate(ctx context.Context) (result string, installed bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	resp, err := ghGet(ctx, "https://api.github.com/repos/"+updateRepo+"/releases/latest", "application/vnd.github+json")
	if err != nil {
		return "", false, err
	}
	var rel ghRelease
	err = json.NewDecoder(resp.Body).Decode(&rel)
	resp.Body.Close()
	if err != nil {
		return "", false, err
	}
	if !newer(rel.Tag, version) {
		return "up to date (" + version + ")", false, nil
	}
	asset := func(name string) string {
		for _, a := range rel.Assets {
			if a.Name == name {
				return a.URL
			}
		}
		return ""
	}
	exeURL, sumURL := asset("wa-digest.exe"), asset("SHA256SUMS.txt")
	if exeURL == "" || sumURL == "" {
		return "", false, fmt.Errorf("release %s is missing wa-digest.exe or SHA256SUMS.txt", rel.Tag)
	}
	// expected hash
	r, err := ghGet(ctx, sumURL, "application/octet-stream")
	if err != nil {
		return "", false, err
	}
	sums, _ := io.ReadAll(io.LimitReader(r.Body, 1<<16))
	r.Body.Close()
	want := ""
	for _, line := range strings.Split(string(sums), "\n") {
		f := strings.Fields(line)
		if len(f) == 2 && strings.TrimPrefix(f[1], "*") == "wa-digest.exe" {
			want = strings.ToLower(f[0])
		}
	}
	if len(want) != 64 {
		return "", false, fmt.Errorf("no hash for wa-digest.exe in SHA256SUMS.txt")
	}
	// download next to the running exe
	exe, err := os.Executable()
	if err != nil {
		return "", false, err
	}
	dir := filepath.Dir(exe)
	newPath, oldPath := filepath.Join(dir, "wa-digest.new.exe"), filepath.Join(dir, "wa-digest.old.exe")
	r, err = ghGet(ctx, exeURL, "application/octet-stream")
	if err != nil {
		return "", false, err
	}
	f, err := os.Create(newPath)
	if err != nil {
		r.Body.Close()
		return "", false, err
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(f, h), r.Body)
	r.Body.Close()
	f.Close()
	if err != nil {
		os.Remove(newPath)
		return "", false, err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		os.Remove(newPath)
		return "", false, fmt.Errorf("checksum mismatch for %s: the file was rejected", rel.Tag)
	}
	// the new file must at least start on this PC and report the expected version
	tctx, tcancel := context.WithTimeout(ctx, 30*time.Second)
	cmd := exec.CommandContext(tctx, newPath, "version")
	hideWindow(cmd)
	out, err := cmd.Output()
	tcancel()
	if err != nil || strings.TrimSpace(string(out)) != strings.TrimPrefix(rel.Tag, "v") {
		os.Remove(newPath)
		return "", false, fmt.Errorf("the new version %s did not start on this PC (%v %q)", rel.Tag, err, strings.TrimSpace(string(out)))
	}
	// swap: a running exe can be renamed on Windows, not overwritten
	_ = os.Remove(oldPath)
	if err := os.Rename(exe, oldPath); err != nil {
		os.Remove(newPath)
		return "", false, err
	}
	if err := os.Rename(newPath, exe); err != nil {
		_ = os.Rename(oldPath, exe) // put the old file back
		return "", false, err
	}
	return "updated " + version + " → " + strings.TrimPrefix(rel.Tag, "v"), true, nil
}

// updater checks once a week, between 03:00 and 04:00 local time.
func updater(ctx context.Context) {
	for range time.Tick(10 * time.Minute) {
		cfg := currentConfig()
		if !cfg.AutoUpdate {
			continue
		}
		now := time.Now().In(cfg.loc())
		st := loadState()
		if now.Hour() != 3 || now.Sub(st.LastUpdateCheck) < 6*24*time.Hour {
			continue
		}
		runUpdate(ctx)
	}
}

// runUpdate is also called from the settings page button.
func runUpdate(ctx context.Context) string {
	updateState(func(st *schedState) { st.LastUpdateCheck = time.Now() })
	res, installed, err := checkUpdate(ctx)
	if err != nil {
		res = "update failed: " + err.Error()
		logf("%s", res)
		_ = sendToSelf(ctx, app.client(), "⚠️ עדכון אוטומטי של סיכום ווטסאפ נכשל. הכלי ממשיך לעבוד בגרסה הנוכחית.\nאין צורך לעשות דבר; אם זה חוזר כמה שבועות, פנה לשחר.\n(פרטים: "+oneLine(err.Error(), 200)+")")
	} else {
		logf("update check: %s", res)
	}
	updateState(func(st *schedState) { st.LastUpdateResult = res })
	if installed {
		logf("restarting into the new version (the scheduled task starts it within 5 minutes)")
		go func() {
			time.Sleep(2 * time.Second)
			if c := app.client(); c != nil {
				c.Disconnect()
			}
			os.Exit(0)
		}()
	}
	return res
}
