// wa-digest — stage 0 spike.
// Links as a WhatsApp linked device, stores TEXT messages locally, never sends
// read receipts or "available" presence. The only send path is sendToSelf.
//
// Usage:
//   wa-digest run     connect (shows QR in data/qr.png on first run), store messages
//   wa-digest stats   print what is stored
// While "run" is active, writing text into data/outbox-self.txt sends it to your
// own "Message yourself" chat (spike test of the summary delivery).
package main

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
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

const dataDir = "data"

func init() {
	// whatsmeow expects the "sqlite3" driver name; register the CGO-free driver under it.
	sql.Register("sqlite3", &sqlite.Driver{})
}

func dsn(name string) string {
	return "file:" + filepath.Join(dataDir, name) + "?_pragma=foreign_keys(1)&_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)"
}

func main() {
	if len(os.Args) < 2 {
		fmt.Println("usage: wa-digest run | stats")
		os.Exit(2)
	}
	_ = os.MkdirAll(dataDir, 0o700)
	switch os.Args[1] {
	case "run":
		if err := run(); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
	case "stats":
		if err := stats(); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
	default:
		fmt.Println("unknown command")
		os.Exit(2)
	}
}

// ---------- message store ----------

type msgStore struct{ db *sql.DB }

func openMsgStore() (*msgStore, error) {
	db, err := sql.Open("sqlite3", dsn("messages.db"))
	if err != nil {
		return nil, err
	}
	_, err = db.Exec(`CREATE TABLE IF NOT EXISTS messages (
		id TEXT NOT NULL, chat_jid TEXT NOT NULL, chat_name TEXT, is_group INTEGER,
		sender_jid TEXT, sender_name TEXT, from_me INTEGER, ts INTEGER NOT NULL,
		text TEXT NOT NULL, quoted TEXT, source TEXT,
		PRIMARY KEY (chat_jid, id))`)
	if err != nil {
		return nil, err
	}
	_, err = db.Exec(`CREATE INDEX IF NOT EXISTS idx_ts ON messages(ts)`)
	return &msgStore{db}, err
}

func (s *msgStore) save(m storedMsg) error {
	_, err := s.db.Exec(`INSERT OR IGNORE INTO messages
		(id, chat_jid, chat_name, is_group, sender_jid, sender_name, from_me, ts, text, quoted, source)
		VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
		m.ID, m.Chat, m.ChatName, b2i(m.IsGroup), m.Sender, m.SenderName, b2i(m.FromMe),
		m.TS.Unix(), m.Text, m.Quoted, m.Source)
	return err
}

type storedMsg struct {
	ID, Chat, ChatName, Sender, SenderName, Text, Quoted, Source string
	IsGroup, FromMe                                              bool
	TS                                                           time.Time
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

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
	// captions of images/documents count as text
	if c := m.GetImageMessage().GetCaption(); c != "" {
		return "[תמונה] " + c, ""
	}
	if c := m.GetDocumentMessage().GetCaption(); c != "" {
		return "[מסמך] " + c, ""
	}
	return "", ""
}

// ---------- names ----------

type namer struct {
	cli    *whatsmeow.Client
	mu     sync.Mutex
	groups map[types.JID]string
}

func (n *namer) chatName(ctx context.Context, chat types.JID, pushName string) string {
	n.mu.Lock()
	defer n.mu.Unlock()
	if chat.Server == types.GroupServer {
		if name, ok := n.groups[chat]; ok {
			return name
		}
		if gi, err := n.cli.GetGroupInfo(ctx, chat); err == nil {
			n.groups[chat] = gi.Name
			return gi.Name
		}
		return chat.User
	}
	if c, err := n.cli.Store.Contacts.GetContact(ctx, chat); err == nil && c.Found {
		for _, s := range []string{c.FullName, c.FirstName, c.PushName, c.BusinessName} {
			if s != "" {
				return s
			}
		}
	}
	if pushName != "" {
		return pushName
	}
	return chat.User
}

// ---------- run ----------

func run() error {
	ctx := context.Background()
	log := waLog.Stdout("wa", "WARN", true)

	store.SetOSInfo("Windows", [3]uint32{10, 0, 0})
	store.DeviceProps.PlatformType = waCompanionReg.DeviceProps_DESKTOP.Enum()

	container, err := sqlstore.New(ctx, "sqlite3", dsn("session.db"), log)
	if err != nil {
		return fmt.Errorf("session store: %w", err)
	}
	device, err := container.GetFirstDevice(ctx)
	if err != nil {
		return err
	}
	ms, err := openMsgStore()
	if err != nil {
		return fmt.Errorf("message store: %w", err)
	}

	cli := whatsmeow.NewClient(device, log)
	// Never send "online"/read receipts automatically.
	cli.AutomaticMessageRerequestFromPhone = true
	nm := &namer{cli: cli, groups: map[types.JID]string{}}

	var nLive, nHist int
	cli.AddEventHandler(func(evt any) {
		switch v := evt.(type) {
		case *events.Message:
			if t, q := textOf(v.Message); t != "" {
				m := storedMsg{
					ID: v.Info.ID, Chat: v.Info.Chat.String(), Sender: v.Info.Sender.String(),
					SenderName: v.Info.PushName, FromMe: v.Info.IsFromMe, IsGroup: v.Info.IsGroup,
					TS: v.Info.Timestamp, Text: t, Quoted: q, Source: "live",
				}
				m.ChatName = nm.chatName(ctx, v.Info.Chat, v.Info.PushName)
				if err := ms.save(m); err != nil {
					fmt.Println("save error:", err)
				}
				nLive++
				fmt.Printf("%s  live message stored (%d this run)\n", time.Now().Format("15:04:05"), nLive)
			}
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
					t, q := textOf(evt.Message)
					if t == "" {
						continue
					}
					m := storedMsg{
						ID: evt.Info.ID, Chat: chat.String(), Sender: evt.Info.Sender.String(),
						SenderName: evt.Info.PushName, FromMe: evt.Info.IsFromMe, IsGroup: evt.Info.IsGroup,
						TS: evt.Info.Timestamp, Text: t, Quoted: q, Source: "history",
					}
					name := conv.GetName()
					if name == "" {
						name = nm.chatName(ctx, chat, evt.Info.PushName)
					}
					m.ChatName = name
					if ms.save(m) == nil {
						nHist++
					}
				}
			}
			fmt.Printf("%s  history batch received, %d history messages stored so far\n", time.Now().Format("15:04:05"), nHist)
		case *events.Connected:
			_ = cli.SendPresence(ctx, types.PresenceUnavailable)
			fmt.Println(time.Now().Format("15:04:05"), " connected (presence: unavailable)")
		case *events.LoggedOut:
			fmt.Println(time.Now().Format("15:04:05"), " LOGGED OUT by the phone — delete data/session.db and run again to re-link")
		case *events.Disconnected:
			fmt.Println(time.Now().Format("15:04:05"), " disconnected — whatsmeow will reconnect")
		}
	})

	if cli.Store.ID == nil {
		qrChan, _ := cli.GetQRChannel(ctx)
		if err := cli.Connect(); err != nil {
			return err
		}
		qrPath, _ := filepath.Abs(filepath.Join(dataDir, "qr.png"))
		for item := range qrChan {
			switch item.Event {
			case "code":
				_ = qrcode.WriteFile(item.Code, qrcode.Medium, 512, qrPath)
				fmt.Println(time.Now().Format("15:04:05"), " QR ready (refreshes every ~20s):", qrPath)
			case "success":
				_ = os.Remove(qrPath)
				fmt.Println(time.Now().Format("15:04:05"), " LINKED successfully")
			default:
				fmt.Println("QR event:", item.Event)
			}
		}
	} else if err := cli.Connect(); err != nil {
		return err
	}

	// spike: outbox file → message to self only
	go func() {
		outbox := filepath.Join(dataDir, "outbox-self.txt")
		for range time.Tick(3 * time.Second) {
			b, err := os.ReadFile(outbox)
			if err != nil || len(strings.TrimSpace(string(b))) == 0 {
				continue
			}
			_ = os.Remove(outbox)
			if err := sendToSelf(ctx, cli, string(b)); err != nil {
				fmt.Println("send-to-self error:", err)
			} else {
				fmt.Println(time.Now().Format("15:04:05"), " sent to self")
			}
		}
	}()

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	<-sig
	cli.Disconnect()
	return nil
}

// sendToSelf is the ONLY send path in this program. The target is always the
// owner's own number; there is no parameter for a recipient.
func sendToSelf(ctx context.Context, cli *whatsmeow.Client, text string) error {
	if cli.Store.ID == nil {
		return fmt.Errorf("not linked")
	}
	self := cli.Store.ID.ToNonAD()
	_, err := cli.SendMessage(ctx, self, &waE2E.Message{Conversation: proto.String(text)})
	return err
}

// ---------- stats ----------

func stats() error {
	ms, err := openMsgStore()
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
	rows, err := ms.db.Query(`SELECT source, COUNT(*) FROM messages GROUP BY source`)
	if err == nil {
		for rows.Next() {
			var s string
			var c int
			_ = rows.Scan(&s, &c)
			fmt.Printf("  %s: %d\n", s, c)
		}
		rows.Close()
	}
	rows, err = ms.db.Query(`SELECT chat_name, is_group, COUNT(*), MAX(ts) FROM messages GROUP BY chat_jid ORDER BY MAX(ts) DESC LIMIT 15`)
	if err != nil {
		return err
	}
	defer rows.Close()
	fmt.Println("top chats by last activity:")
	for rows.Next() {
		var name sql.NullString
		var g, c int
		var ts int64
		_ = rows.Scan(&name, &g, &c, &ts)
		kind := "private"
		if g == 1 {
			kind = "group"
		}
		fmt.Printf("  %-7s %5d msgs  last %s  %s\n", kind, c, time.Unix(ts, 0).Format("01-02 15:04"), name.String)
	}
	return nil
}
