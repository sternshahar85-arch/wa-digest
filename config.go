package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"
	_ "time/tzdata" // Windows has no IANA tz database
)

// Config lives in data/config.json; created with defaults on first run.
type Config struct {
	OwnerName      string   `json:"owner_name"`     // used in the AI prompt ("summary for ...")
	AICommand      []string `json:"ai_command"`     // prompt goes on stdin; summary read from stdout
	IncludeChats   []string `json:"include_chats"`  // empty = all chats; else substrings of chat name or JID
	ExcludeChats   []string `json:"exclude_chats"`  // substrings of chat name or JID
	RetentionDays  int      `json:"retention_days"` // messages older than this are deleted
	Timezone       string   `json:"timezone"`
	Slots          []int    `json:"slots"` // hours; first = morning opener, last = daily summary
	MaxPromptChars int      `json:"max_prompt_chars"`
}

var (
	// Shahar's machine: Claude Code, no tools, no MCP, no session saved.
	claudeCommand = []string{"claude", "-p", "--tools", "", "--strict-mcp-config", "--no-session-persistence", "--setting-sources", "project"}
	// Friend's machine: Codex signed in with ChatGPT, read-only sandbox, prompt from stdin.
	codexCommand = []string{"codex", "exec", "--sandbox", "read-only", "--skip-git-repo-check", "-"}
)

func defaultConfig() Config {
	return Config{
		OwnerName:      "",
		AICommand:      claudeCommand,
		IncludeChats:   []string{},
		ExcludeChats:   []string{},
		RetentionDays:  30,
		Timezone:       "Asia/Jerusalem",
		Slots:          []int{8, 10, 12, 14, 16, 18, 20},
		MaxPromptChars: 150000,
	}
}

func configPath() string { return filepath.Join(dataDir, "config.json") }

func loadConfig() (Config, error) {
	c := defaultConfig()
	b, err := os.ReadFile(configPath())
	if os.IsNotExist(err) {
		out, _ := json.MarshalIndent(c, "", "  ")
		return c, os.WriteFile(configPath(), out, 0o600)
	}
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return c, err
	}
	return c, nil
}

func (c Config) loc() *time.Location {
	l, err := time.LoadLocation(c.Timezone)
	if err != nil {
		return time.Local
	}
	return l
}

// allowed reports whether a chat passes the include/exclude filters.
// Status broadcasts and channels (newsletters) are never included.
func (c Config) allowed(chatJID, chatName string) bool {
	if strings.HasPrefix(chatJID, "status@") || strings.HasSuffix(chatJID, "@broadcast") || strings.HasSuffix(chatJID, "@newsletter") {
		return false
	}
	match := func(list []string) bool {
		for _, p := range list {
			p = strings.TrimSpace(p)
			if p != "" && (strings.Contains(chatName, p) || strings.Contains(chatJID, p)) {
				return true
			}
		}
		return false
	}
	if match(c.ExcludeChats) {
		return false
	}
	if len(c.IncludeChats) == 0 {
		return true
	}
	return match(c.IncludeChats)
}
