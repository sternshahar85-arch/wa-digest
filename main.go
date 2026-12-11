// wa-digest: reads WhatsApp as a linked device, stores TEXT messages locally,
// sends scheduled summaries to the owner's own "Message yourself" chat, and
// gives Claude read-only access (MCP). Never sends read receipts, typing or
// "online" presence. The only send path is sendToSelf.
//
// Commands:
//
//	wa-digest run                 connect (QR in data/qr.png on first run), store, summarize on schedule
//	wa-digest stats               what is stored
//	wa-digest preview [hours]     print a summary of the last N hours (default 2) without sending
//	wa-digest mcp                 read-only MCP server for Claude (stdio)
//	wa-digest install             copy to %LOCALAPPDATA%\wa-digest, autostart task, desktop shortcut
//	wa-digest version             print the version
//
// While "run" is active: writing a number of hours into data/trigger-summary.txt
// sends a test summary of that many hours to your own chat.
package main

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/skip2/go-qrcode"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waCompanionReg"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"
	"modernc.org/sqlite"
)

// version is set by the release build (-ldflags "-X main.version=1.2.3").
var version = "0.2.0-dev"

const (
	dataDir  = "data"
	lockAddr = "127.0.0.1:47811" // single-instance lock (later also the settings page)
)

func init() {
	// whatsmeow expects the "sqlite3" driver name; register the CGO-free driver under it.
	sql.Register("sqlite3", &sqlite.Driver{})
}

func dsn(name string) string {
	return "file:" + filepath.Join(dataDir, name) + "?_pragma=foreign_keys(1)&_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)"
}

var logOut io.Writer = os.Stdout

func logf(format string, a ...any) {
	fmt.Fprintf(logOut, time.Now().Format("2006-01-02 15:04:05")+"  "+format+"\n", a...)
}

func main() {
	if len(os.Args) < 2 {
		// double-click: install, or repair an existing install
		err := install()
		if err != nil {
			fmt.Println("\nההתקנה נכשלה:", err)
			fmt.Println("צלם את המסך הזה ושלח לשחר.")
		}
		fmt.Println("\nלחץ Enter לסגירת החלון.")
		_, _ = fmt.Scanln()
		return
	}
	// always work next to the exe, so shortcuts / Task Scheduler / Claude find data/
	if exe, err := os.Executable(); err == nil {
		_ = os.Chdir(filepath.Dir(exe))
	}
	_ = os.MkdirAll(dataDir, 0o700)
	var err error
	switch os.Args[1] {
	case "run":
		err = run()
	case "stats":
		err = stats()
	case "preview":
		err = preview()
	case "mcp":
		err = runMCP()
	case "version":
		fmt.Println(version)
	case "install":
		err = install()
	default:
		err = fmt.Errorf("unknown command %q", os.Args[1])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

// ---------- text extraction ----------

// textOf returns the plain text of a message and the quoted text, or "" if not text.
func textOf(m *waE2E.Message) (string, string) {
	if m == nil {
		return "", ""
	}
	if t := m.GetConversation(); t != "" {
		return t, ""
	}
	if ext := m.GetExtendedTextMessage(); ext != nil && ext.GetText() != "" {
		q := ""
		if qm := ext.GetContextInfo().GetQuotedMessage(); qm != nil {
			q, _ = textOf(qm)
		}
		return ext.GetText(), q
	}
	if c := m.GetImageMessage().GetCaption(); c != "" {
		return "[תמונה] " + c, ""
	}
	if c := m.GetDocumentMessage().GetCaption(); c != "" {
		return "[מסמך] " + c, ""
	}
	if c := m.GetVideoMessage().GetCaption(); c != "" {
		return "[וידאו] " + c, ""
	}
	return "", ""
}

// ---------- names and LID → phone-number merge ----------

type namer struct {
	mu     sync.Mutex
	groups map[types.JID]string
}

func (n *namer) c() *whatsmeow.Client { return app.client() }

// canonical maps a hidden-user (LID) JID to the phone-number JID when known,
// so one person never shows up as two chats.
func (n *namer) canonical(ctx context.Context, j types.JID) types.JID {
	if j.Server == types.HiddenUserServer {
		if pn, err := n.c().Store.LIDs.GetPNForLID(ctx, j); err == nil && !pn.IsEmpty() {
			return pn.ToNonAD()
		}
	}
	return j.ToNonAD()
}

func (n *namer) contactName(ctx context.Context, j types.JID) string {
	if c, err := n.c().Store.Contacts.GetContact(ctx, j); err == nil && c.Found {
		for _, s := range []string{c.FullName, c.FirstName, c.PushName, c.BusinessName} {
			if s != "" {
				return s
			}
		}
	}
	return ""
}

func (n *namer) chatName(ctx context.Context, chat types.JID, pushName string) string {
	if chat.Server == types.GroupServer {
		n.mu.Lock()
		name, ok := n.groups[chat]
		n.mu.Unlock()
		if ok {
			return name
		}
		if gi, err := n.c().GetGroupInfo(ctx, chat); err == nil {
			n.mu.Lock()
			n.groups[chat] = gi.Name
			n.mu.Unlock()
			return gi.Name
		}
		return chat.User
	}
	if s := n.contactName(ctx, chat); s != "" {
		return s
	}
	if pushName != "" {
		return pushName
	}
	return chat.User
}

func (n *namer) senderName(ctx context.Context, sender types.JID, pushName string) string {
	if s := n.contactName(ctx, n.canonical(ctx, sender)); s != "" {
		return s
	}
	return pushName
}

func (n *namer) toStored(ctx context.Context, evt *events.Message, chatNameHint, source string) (storedMsg, bool) {
	t, q := textOf(evt.Message)
	if t == "" {
		return storedMsg{}, false
	}
	chat := n.canonical(ctx, evt.Info.Chat)
	sender := n.canonical(ctx, evt.Info.Sender)
	name := chatNameHint
	if name == "" || evt.Info.Chat.Server == types.HiddenUserServer {
		name = n.chatName(ctx, chat, evt.Info.PushName)
	}
	return storedMsg{
		ID: evt.Info.ID, Chat: chat.String(), ChatName: name, IsGroup: evt.Info.IsGroup,
		Sender: sender.String(), SenderName: n.senderName(ctx, evt.Info.Sender, evt.Info.PushName),
		FromMe: evt.Info.IsFromMe, TS: evt.Info.Timestamp, Text: t, Quoted: q, Source: source,
	}, true
}

// mergeLIDChats re-keys stored LID chats whose phone number is now known.
func mergeLIDChats(ctx context.Context, ms *msgStore, nm *namer) {
	lids, err := ms.lidChats()
	if err != nil {
		return
	}
	merged := 0
	for _, l := range lids {
		j, err := types.ParseJID(l)
		if err != nil {
			continue
		}
		pn := nm.canonical(ctx, j)
		if pn.Server == types.HiddenUserServer {
			continue
		}
		if ms.rekeyChat(l, pn.String(), nm.chatName(ctx, pn, "")) == nil {
			merged++
		}
	}
	if merged > 0 {
		logf("merged %d LID chats into phone-number chats", merged)
	}
}

// ---------- run ----------

var errRelink = fmt.Errorf("relink requested")

func run() error {
	ln, err := net.Listen("tcp", lockAddr)
	if err != nil {
		return fmt.Errorf("wa-digest is already running (port %s busy)", lockAddr)
	}
	defer ln.Close()

	lf, err := os.OpenFile(filepath.Join(dataDir, "wa-digest.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err == nil {
		logOut = io.MultiWriter(os.Stdout, lf)
		defer lf.Close()
		_ = debug.SetCrashOutput(lf, debug.CrashOptions{}) // a crash leaves its reason in the log
	}
	logf("wa-digest %s starting", version)

	cfg, err := loadConfig()
	if err != nil {
		return fmt.Errorf("config.json: %w", err)
	}
	if err := setConfig(cfg); err != nil { // also writes any new default fields
		return err
	}
	ctx := context.Background()
	wlog := waLog.Stdout("wa", "ERROR", false)

	store.SetOSInfo("Windows", [3]uint32{10, 0, 0})
	store.DeviceProps.PlatformType = waCompanionReg.DeviceProps_DESKTOP.Enum()
	if cfg.FullHistory { // only takes effect when linking
		store.DeviceProps.RequireFullSync = proto.Bool(true)
		store.DeviceProps.HistorySyncConfig.FullSyncDaysLimit = proto.Uint32(3650)
		store.DeviceProps.HistorySyncConfig.FullSyncSizeMbLimit = proto.Uint32(102400)
	}

	container, err := sqlstore.New(ctx, "sqlite3", dsn("session.db"), wlog)
	if err != nil {
		return fmt.Errorf("session store: %w", err)
	}
	ms, err := openMsgStore(false)
	if err != nil {
		return fmt.Errorf("message store: %w", err)
	}
	nm := &namer{groups: map[types.JID]string{}}

	startUI(ctx, ln, ms)
	go scheduler(ctx, ms)
	go maintenance(ctx, ms, nm)
	go testTrigger(ctx, ms)
	go membersTrigger(ctx, nm)
	go updater(ctx)

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sig
		logf("stopping")
		if c := app.client(); c != nil {
			c.Disconnect()
		}
		os.Exit(0)
	}()

	for {
		err := session(ctx, container, ms, nm, wlog)
		if err != errRelink {
			return err
		}
		logf("the phone removed this device — waiting for a new QR scan")
		time.Sleep(3 * time.Second)
	}
}

// session links (if needed) and stays connected until the phone removes the device.
func session(ctx context.Context, container *sqlstore.Container, ms *msgStore, nm *namer, wlog waLog.Logger) error {
	device, err := container.GetFirstDevice(ctx)
	if err != nil {
		return err
	}
	cli := whatsmeow.NewClient(device, wlog)
	app.set(func(a *appState) { a.cli = cli })
	keep := func(m storedMsg) bool { return currentConfig().allowed(m.Chat, m.ChatName) }
	relink := make(chan struct{})
	var relinkOnce sync.Once

	var nHist int
	cli.AddEventHandler(func(evt any) {
		switch v := evt.(type) {
		case *events.Message:
			if m, ok := nm.toStored(ctx, v, "", "live"); ok && keep(m) {
				if err := ms.save(m); err != nil {
					logf("save error: %v", err)
				}
			}
		case *events.UndecryptableMessage:
			app.set(func(a *appState) { a.undecryptable++ })
		case *events.HistorySync:
			for _, conv := range v.Data.GetConversations() {
				chat, err := types.ParseJID(conv.GetID())
				if err != nil {
					continue
				}
				for _, hm := range conv.GetMessages() {
					evt, err := cli.ParseWebMessage(chat, hm.GetMessage())
					if err != nil {
						continue
					}
					if m, ok := nm.toStored(ctx, evt, conv.GetName(), "history"); ok && keep(m) && ms.save(m) == nil {
						nHist++
					}
				}
			}
			logf("history batch: %d history messages stored so far", nHist)
		case *events.Connected:
			_ = cli.SendPresence(ctx, types.PresenceUnavailable)
			logf("connected (presence: unavailable)")
			go mergeLIDChats(ctx, ms, nm)
		case *events.LoggedOut:
			logf("LOGGED OUT by the phone (reason %v) — link again", v.Reason)
			app.set(func(a *appState) { a.loggedOut = true })
			relinkOnce.Do(func() { close(relink) })
		case *events.Disconnected:
			logf("disconnected — reconnecting automatically")
		}
	})

	if cli.Store.ID == nil {
		// keep offering fresh QR codes until the phone links (a QR round lasts ~2 minutes)
		qrPath, _ := filepath.Abs(filepath.Join(dataDir, "qr.png"))
		for linked := false; !linked; {
			qrChan, _ := cli.GetQRChannel(ctx)
			if err := cli.Connect(); err != nil {
				return err
			}
			for item := range qrChan {
				switch item.Event {
				case "code":
					app.set(func(a *appState) { a.qr = item.Code })
					_ = qrcode.WriteFile(item.Code, qrcode.Medium, 512, qrPath)
					logf("QR ready (refreshes every ~20s): %s", qrPath)
				case "success":
					_ = os.Remove(qrPath)
					app.set(func(a *appState) { a.qr, a.loggedOut = "", false })
					logf("LINKED successfully")
					linked = true
				default:
					logf("QR event: %s — starting a new QR round", item.Event)
				}
			}
			if !linked {
				cli.Disconnect()
				time.Sleep(2 * time.Second)
			}
		}
	} else if err := cli.Connect(); err != nil {
		return err
	}

	<-relink
	cli.Disconnect()
	return errRelink
}

// sendToSelf is the ONLY send path in this program. The target is always the
// owner's own number; there is no parameter for a recipient.
func sendToSelf(ctx context.Context, cli *whatsmeow.Client, text string) error {
	if cli == nil || cli.Store.ID == nil {
		return fmt.Errorf("not linked")
	}
	self := cli.Store.ID.ToNonAD()
	_, err := cli.SendMessage(ctx, self, &waE2E.Message{Conversation: proto.String(text)})
	return err
}

// ---------- scheduling ----------

func scheduler(ctx context.Context, ms *msgStore) {
	cfg := currentConfig()
	if loadState().LastSlot.IsZero() {
		// first start: no instant summary; begin with the next slot
		updateState(func(st *schedState) { st.LastSlot = latestSlot(time.Now(), cfg.Slots, cfg.loc()).At })
		logf("scheduler: first start, next summary at the next slot")
	}
	for {
		cfg = currentConfig()
		st := loadState()
		s := latestSlot(time.Now(), cfg.Slots, cfg.loc())
		if s.At.After(st.LastSlot) && app.connected() {
			// give live messages a minute to settle after reconnect / at the slot time
			time.Sleep(30 * time.Second)
			from := windowStart(s, cfg.Slots, st.LastSlot)
			res := summarizeAndSend(ctx, cfg, ms, s.Kind, from, s.At)
			updateState(func(st *schedState) { st.LastSlot, st.LastSentAt, st.LastResult = s.At, time.Now(), res })
		}
		time.Sleep(30 * time.Second)
	}
}

// summarizeAndSend returns a short result string for state/logs.
func summarizeAndSend(ctx context.Context, cfg Config, ms *msgStore, kind slotKind, from, to time.Time) string {
	loc := cfg.loc()
	msgs, err := ms.between(cfg, from, to)
	if err != nil {
		logf("summary: read error %v", err)
		return "read error"
	}
	if !hasIncoming(msgs) {
		logf("summary %s %s: nothing new, skipped", kind.title(), to.In(loc).Format("15:04"))
		return "skipped (nothing new)"
	}
	period := fmt.Sprintf("%s–%s", from.In(loc).Format("02/01 15:04"), to.In(loc).Format("02/01 15:04"))
	header := fmt.Sprintf("%s %s–%s", kind.title(), from.In(loc).Format("15:04"), to.In(loc).Format("15:04"))
	summary, err := runAI(ctx, cfg, buildPrompt(cfg, msgs, period))
	var text string
	result := "sent"
	if err != nil {
		logf("summary: AI failed: %v", err)
		text = fmt.Sprintf("⚠️ %s נכשל.\nיש %d הודעות חדשות ב-%d שיחות.\nמה לעשות: %s\n(פרטים טכניים: %s)",
			header, len(msgs), countChats(msgs), fixStep(err), oneLine(err.Error(), 200))
		result = "AI failed, fallback sent"
	} else {
		text = header + "\n\n" + summary
	}
	if err := sendToSelf(ctx, app.client(), text); err != nil {
		logf("summary: send failed: %v", err)
		return "send failed"
	}
	logf("summary %s: %s (%d msgs, %d chats)", header, result, len(msgs), countChats(msgs))
	return result
}

func maintenance(ctx context.Context, ms *msgStore, nm *namer) {
	for {
		cfg := currentConfig()
		if n, err := ms.prune(cfg.RetentionDays); err == nil && n > 0 {
			logf("retention: deleted %d messages older than %d days", n, cfg.RetentionDays)
		}
		time.Sleep(6 * time.Hour)
		mergeLIDChats(ctx, ms, nm)
	}
}

// testTrigger: data/trigger-summary.txt containing a number of hours → test summary now.
func testTrigger(ctx context.Context, ms *msgStore) {
	p := filepath.Join(dataDir, "trigger-summary.txt")
	for range time.Tick(3 * time.Second) {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		_ = os.Remove(p)
		h, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimPrefix(string(b), string(rune(0xFEFF)))), 64)
		if err != nil || h <= 0 {
			h = 2
		}
		now := time.Now()
		logf("test summary requested: last %.1f hours", h)
		summarizeAndSend(ctx, currentConfig(), ms, kindInterim, now.Add(-time.Duration(h*float64(time.Hour))), now)
	}
}

// ---------- preview / stats ----------

func preview() error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	h := 2.0
	if len(os.Args) > 2 {
		if v, err := strconv.ParseFloat(os.Args[2], 64); err == nil && v > 0 {
			h = v
		}
	}
	ms, err := openMsgStore(true)
	if err != nil {
		return err
	}
	now := time.Now()
	from := now.Add(-time.Duration(h * float64(time.Hour)))
	msgs, err := ms.between(cfg, from, now)
	if err != nil {
		return err
	}
	fmt.Printf("%d messages in %d chats; asking the AI...\n\n", len(msgs), countChats(msgs))
	if len(msgs) == 0 {
		return nil
	}
	loc := cfg.loc()
	out, err := runAI(context.Background(), cfg, buildPrompt(cfg, msgs, from.In(loc).Format("02/01 15:04")+"–"+now.In(loc).Format("02/01 15:04")))
	if err != nil {
		fmt.Println("AI failed:", err)
		fmt.Println("fix step:", fixStep(err))
		return nil
	}
	fmt.Println(out)
	return nil
}

func stats() error {
	ms, err := openMsgStore(true)
	if err != nil {
		return err
	}
	var n, chats int
	var minTS, maxTS sql.NullInt64
	_ = ms.db.QueryRow(`SELECT COUNT(*), COUNT(DISTINCT chat_jid), MIN(ts), MAX(ts) FROM messages`).Scan(&n, &chats, &minTS, &maxTS)
	fmt.Printf("messages: %d in %d chats\n", n, chats)
	if n > 0 {
		fmt.Printf("oldest: %s   newest: %s\n", time.Unix(minTS.Int64, 0).Format("2006-01-02 15:04"), time.Unix(maxTS.Int64, 0).Format("2006-01-02 15:04"))
	}
	var lid int
	_ = ms.db.QueryRow(`SELECT COUNT(DISTINCT chat_jid) FROM messages WHERE chat_jid LIKE '%@lid'`).Scan(&lid)
	fmt.Printf("chats still keyed by LID (phone unknown): %d\n", lid)
	st := loadState()
	if !st.LastSlot.IsZero() {
		fmt.Printf("last slot: %s  result: %s\n", st.LastSlot.Format("2006-01-02 15:04"), st.LastResult)
	}
	return nil
}
