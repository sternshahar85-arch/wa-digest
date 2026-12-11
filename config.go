package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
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
	// Set from the settings page. Until SelectionDone, everything is stored so the
	// first choice can be made with history; after it, unchosen groups are not kept.
	SelectionDone  bool     `json:"selection_done"`
	SelectedGroups []string `json:"selected_groups"` // group JIDs
	IncludePrivate bool     `json:"include_private"`
	FullHistory    bool     `json:"full_history"` // ask the phone for full history when linking
	AutoUpdate     bool     `json:"auto_update"`  // weekly check for a new release on GitHub
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// ---------- live config shared by the running program ----------

var (
	cfgMu  sync.RWMutex
	cfgCur Config
)

func currentConfig() Config {
	cfgMu.RLock()
	defer cfgMu.RUnlock()
	return cfgCur
}

func setConfig(c Config) error {
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(configPath(), b, 0o600); err != nil {
		return err
	}
	cfgMu.Lock()
	cfgCur = c
	cfgMu.Unlock()
	return nil
}

var (
	// Shahar's machine: Claude Code, no tools, no MCP, no session saved.
	claudeCommand = []string{"claude", "-p", "--tools", "", "--strict-mcp-config", "--no-session-persistence", "--setting-sources", "project"}
	// Friend's machine: Codex signed in with ChatGPT, read-only sandbox, no saved
	// session, prompt from stdin; {OUT} = file that receives only the final answer.
	codexCommand = []string{"codex", "exec", "--sandbox", "read-only", "--skip-git-repo-check", "--ephemeral", "--color", "never", "-o", "{OUT}", "-"}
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
		IncludePrivate: true,
		FullHistory:    true,
		AutoUpdate:     true,
	}
}

func configPath() string { return filepath.Join(dataDir, "config.json") }

// usesCodex: the AI command is the Codex CLI (friend's setup).
func (c Config) usesCodex() bool {
	return len(c.AICommand) > 0 && strings.HasPrefix(strings.ToLower(filepath.Base(c.AICommand[0])), "codex")
}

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
	// Setup choice (settings page): which groups are read, and whether private chats are.
	if c.SelectionDone {
		if strings.HasSuffix(chatJID, "@g.us") {
			if !contains(c.SelectedGroups, chatJID) {
				return false
			}
		} else if !c.IncludePrivate {
			return false
		}
	}
	if len(c.IncludeChats) == 0 {
		return true
	}
	return match(c.IncludeChats)
}
