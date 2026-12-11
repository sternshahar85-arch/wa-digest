package main

// Group member export (read-only). While "run" is active, write part of a group
// name into data/trigger-members.txt → data/members-<group>.tsv with
// name, phone, admin flag for every participant.

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"
)

func membersTrigger(ctx context.Context, cli *whatsmeow.Client, nm *namer) {
	p := filepath.Join(dataDir, "trigger-members.txt")
	for range time.Tick(3 * time.Second) {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		_ = os.Remove(p)
		q := strings.TrimSpace(strings.TrimPrefix(string(b), string(rune(0xFEFF))))
		if q == "" {
			continue
		}
		if err := exportMembers(ctx, cli, nm, q); err != nil {
			logf("members export %q: %v", q, err)
		}
	}
}

func exportMembers(ctx context.Context, cli *whatsmeow.Client, nm *namer, q string) error {
	gctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	groups, err := cli.GetJoinedGroups(gctx)
	if err != nil {
		return err
	}
	var hit []*types.GroupInfo
	for _, g := range groups {
		if strings.Contains(g.Name, q) || g.JID.String() == q {
			hit = append(hit, g)
		}
	}
	if len(hit) != 1 {
		names := []string{}
		for _, g := range hit {
			names = append(names, g.Name)
		}
		return fmt.Errorf("%d groups match (need exactly 1): %s", len(hit), strings.Join(names, " | "))
	}
	g := hit[0]
	var sb strings.Builder
	sb.WriteString("name_in_my_contacts\twhatsapp_profile_name\tphone\tadmin\n")
	for _, pt := range g.Participants {
		pn := pt.PhoneNumber
		if pn.IsEmpty() && pt.JID.Server == types.DefaultUserServer {
			pn = pt.JID
		}
		if pn.IsEmpty() && !pt.LID.IsEmpty() {
			if x, err := cli.Store.LIDs.GetPNForLID(ctx, pt.LID); err == nil {
				pn = x
			}
		}
		contact, push := "", ""
		for _, j := range []types.JID{pn, pt.LID, pt.JID} {
			if j.IsEmpty() {
				continue
			}
			if c, err := cli.Store.Contacts.GetContact(ctx, j.ToNonAD()); err == nil && c.Found {
				if contact == "" {
					contact = firstNonEmpty(c.FullName, c.FirstName)
				}
				if push == "" {
					push = firstNonEmpty(c.PushName, c.BusinessName)
				}
			}
		}
		phone := ""
		if !pn.IsEmpty() {
			phone = "+" + pn.User
		}
		admin := ""
		if pt.IsSuperAdmin {
			admin = "owner"
		} else if pt.IsAdmin {
			admin = "admin"
		}
		fmt.Fprintf(&sb, "%s\t%s\t%s\t%s\n", contact, push, phone, admin)
	}
	safe := regexp.MustCompile(`[^\p{L}\p{N}]+`).ReplaceAllString(g.Name, "-")
	out := filepath.Join(dataDir, "members-"+strings.Trim(safe, "-")+".tsv")
	if err := os.WriteFile(out, []byte(sb.String()), 0o600); err != nil {
		return err
	}
	logf("members export: %d participants of %q → %s", len(g.Participants), g.Name, out)
	return nil
}

func firstNonEmpty(s ...string) string {
	for _, x := range s {
		if x != "" {
			return x
		}
	}
	return ""
}
