package main

// Shared runtime state: the current WhatsApp client (replaced after a re-link),
// the QR code while linking, and fault counters for the status page and report.

import (
	"sync"
	"time"

	"go.mau.fi/whatsmeow"
)

type appState struct {
	mu            sync.Mutex
	cli           *whatsmeow.Client
	qr            string // current QR code text while waiting to be linked
	loggedOut     bool   // the phone removed this linked device
	undecryptable int    // messages WhatsApp could not decrypt (normal right after linking)
	started       time.Time
	aiCheck       string // result of the last "check AI" button
	aiCheckAt     time.Time
	busy          string // a running background action shown on the page
}

var app = &appState{started: time.Now()}

func (a *appState) client() *whatsmeow.Client {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cli
}

func (a *appState) set(f func(a *appState)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	f(a)
}

func (a *appState) snapshot() appState {
	a.mu.Lock()
	defer a.mu.Unlock()
	return appState{cli: a.cli, qr: a.qr, loggedOut: a.loggedOut, undecryptable: a.undecryptable,
		started: a.started, aiCheck: a.aiCheck, aiCheckAt: a.aiCheckAt, busy: a.busy}
}

// connected: linked and online right now.
func (a *appState) connected() bool {
	c := a.client()
	return c != nil && c.Store.ID != nil && c.IsConnected()
}
