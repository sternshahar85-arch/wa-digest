package main

// "wa-digest install" (also what a double-click on the downloaded exe should
// be followed by): one step that sets the PC up for a non-technical user.
//
//  1. copies the exe to %LOCALAPPDATA%\wa-digest (outside OneDrive / Drive)
//  2. writes config.json for the chosen AI (--ai codex, the default, or --ai claude)
//  3. installs the Codex CLI with OpenAI's official installer when it is missing
//  4. registers the Task Scheduler entry: at logon + every 5 minutes, hidden,
//     one copy only (the 5-minute repeat restarts it after a crash or an update)
//  5. puts a "סיכום ווטסאפ" shortcut to the settings page on the desktop
//  6. starts it and opens the settings page (QR → AI login → test summary)

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf16"
)

var taskName = func() string {
	if v := os.Getenv("WA_DIGEST_TASK"); v != "" { // tests only
		return v
	}
	return "wa-digest"
}()

func install() error {
	ai, open := "codex", true
	for i := 2; i < len(os.Args); i++ {
		switch os.Args[i] {
		case "--ai":
			if i+1 < len(os.Args) {
				ai = os.Args[i+1]
				i++
			}
		case "--no-open":
			open = false
		}
	}
	if ai != "codex" && ai != "claude" {
		return fmt.Errorf("--ai must be codex or claude")
	}
	src, err := os.Executable()
	if err != nil {
		return err
	}
	home := filepath.Join(os.Getenv("LOCALAPPDATA"), "wa-digest")
	if v := os.Getenv("WA_DIGEST_HOME"); v != "" { // tests only
		home = v
	}
	dst := filepath.Join(home, "wa-digest.exe")
	step := func(n int, s string) { fmt.Printf("[%d/6] %s\n", n, s) }

	// 1. copy (stop a running copy first, never this process)
	step(1, "מעתיק את התוכנה אל "+home)
	_ = quiet("schtasks", "/End", "/TN", taskName)
	// only a copy running from the install folder, never this process
	_ = quiet("powershell", "-NoProfile", "-Command", fmt.Sprintf(
		"Get-Process wa-digest -ErrorAction SilentlyContinue | Where-Object { $_.Path -eq '%s' -and $_.Id -ne %d } | Stop-Process -Force",
		strings.ReplaceAll(dst, "'", "''"), os.Getpid()))
	time.Sleep(2 * time.Second)
	if err := os.MkdirAll(filepath.Join(home, dataDirName()), 0o700); err != nil {
		return err
	}
	if !samePath(src, dst) {
		if err := copyFile(src, dst); err != nil {
			return fmt.Errorf("copy: %w", err)
		}
	}
	if err := os.Chdir(home); err != nil {
		return err
	}

	// 2. config (an existing one is kept)
	step(2, "הגדרות")
	if !fileExists(configPath()) {
		c := defaultConfig()
		if ai == "codex" {
			c.AICommand = codexCommand
		}
		if err := setConfig(c); err != nil {
			return err
		}
	}
	cfg, _ := loadConfig()

	// 3. Codex CLI
	step(3, "תוכנת ה-AI")
	if cfg.usesCodex() && !fileExists(aiExecutable("codex")) {
		fmt.Println("    מתקין את Codex של OpenAI (התקנה רשמית, כדקה)...")
		cmd := exec.Command("powershell", "-NoProfile", "-ExecutionPolicy", "Bypass", "-Command",
			"irm https://chatgpt.com/codex/install.ps1 | iex")
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			fmt.Println("    ⚠️ התקנת Codex נכשלה. אפשר להמשיך; דף ההגדרות יראה מה חסר.", err)
		}
	}

	// 4. autostart
	step(4, "הפעלה אוטומטית בכל כניסה למחשב")
	if err := registerTask(dst, home); err != nil {
		return fmt.Errorf("task: %w", err)
	}

	// 5. desktop shortcut to the settings page
	step(5, "קיצור דרך בשולחן העבודה")
	url := settingsURL(uiToken())
	if desk := desktopDir(); desk != "" && os.Getenv("WA_DIGEST_HOME") == "" {
		_ = os.WriteFile(filepath.Join(desk, "סיכום ווטסאפ.url"),
			[]byte("[InternetShortcut]\r\nURL="+url+"\r\n"), 0o600)
	}

	// 6. start and open the page
	step(6, "מפעיל")
	if err := quiet("schtasks", "/Run", "/TN", taskName); err != nil {
		return fmt.Errorf("start: %w", err)
	}
	fmt.Println("\nההתקנה הסתיימה. דף ההגדרות נפתח בדפדפן:", url)
	if open {
		for i := 0; i < 60; i++ { // wait up to 30 s for the app to listen
			if c, err := net.DialTimeout("tcp", lockAddr, time.Second); err == nil {
				c.Close()
				break
			}
			time.Sleep(500 * time.Millisecond)
		}
		_ = exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
	}
	return nil
}

func dataDirName() string { return dataDir }

func samePath(a, b string) bool {
	aa, _ := filepath.Abs(a)
	bb, _ := filepath.Abs(b)
	return strings.EqualFold(aa, bb)
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".tmp"
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	_ = os.Remove(dst)
	return os.Rename(tmp, dst)
}

func quiet(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	hideWindow(cmd)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func desktopDir() string {
	out, err := exec.Command("powershell", "-NoProfile", "-Command", "[Environment]::GetFolderPath('Desktop')").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// taskXML: at logon + every 5 minutes; IgnoreNew keeps one copy, so the repeat
// only matters when the app is not running (crash, update, manual stop).
func taskXML(exe, dir string) string {
	esc := func(s string) string {
		r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")
		return r.Replace(s)
	}
	start := time.Now().Format("2006-01-02T15:04:05")
	return `<?xml version="1.0" encoding="UTF-16"?>
<Task version="1.4" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <RegistrationInfo><Description>WhatsApp summaries (wa-digest)</Description></RegistrationInfo>
  <Triggers>
    <LogonTrigger><Enabled>true</Enabled><UserId>` + esc(os.Getenv("USERDOMAIN")+`\`+os.Getenv("USERNAME")) + `</UserId></LogonTrigger>
    <TimeTrigger><Enabled>true</Enabled><StartBoundary>` + start + `</StartBoundary>
      <Repetition><Interval>PT5M</Interval><StopAtDurationEnd>false</StopAtDurationEnd></Repetition></TimeTrigger>
  </Triggers>
  <Principals><Principal id="Author"><LogonType>InteractiveToken</LogonType><RunLevel>LeastPrivilege</RunLevel></Principal></Principals>
  <Settings>
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>
    <StartWhenAvailable>true</StartWhenAvailable>
    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>
    <RestartOnFailure><Interval>PT1M</Interval><Count>999</Count></RestartOnFailure>
    <IdleSettings><StopOnIdleEnd>false</StopOnIdleEnd><RestartOnIdle>false</RestartOnIdle></IdleSettings>
  </Settings>
  <Actions Context="Author">
    <Exec><Command>C:\Windows\System32\conhost.exe</Command><Arguments>--headless "` + esc(exe) + `" run</Arguments><WorkingDirectory>` + esc(dir) + `</WorkingDirectory></Exec>
  </Actions>
</Task>`
}

func registerTask(exe, dir string) error {
	x := taskXML(exe, dir)
	u := utf16.Encode([]rune(x))
	var b bytes.Buffer
	b.Write([]byte{0xFF, 0xFE})
	_ = binary.Write(&b, binary.LittleEndian, u)
	p := filepath.Join(os.TempDir(), "wa-digest-task.xml")
	if err := os.WriteFile(p, b.Bytes(), 0o600); err != nil {
		return err
	}
	defer os.Remove(p)
	return quiet("schtasks", "/Create", "/TN", taskName, "/XML", p, "/F")
}
