package dashboard

import (
	"encoding/json"
	"fmt"
	netmail "net/mail"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/peterretief/yggstore/internal/atomicfile"
	"github.com/peterretief/yggstore/internal/mail"
	"github.com/peterretief/yggstore/internal/site"
)

// Contact form spam: the messages websites' contact forms send to this
// mailbox are looked at once, with the newest rules (site.LooksLikeSpam),
// and those that look like spam go to Junk, where they stay unforwarded.
// Nothing is deleted: a message moved back out of Junk is left alone, and
// forwarded then. The senders of contact messages in Junk are spam's too:
// their next messages go straight there. So do all of those of the senders
// listed in .spam-senders beside the sites (an address, or @domain, a line),
// even ones looked at already.

type contactSpamState struct {
	Checked []string `json:"checked"` // messages looked at already
}

const spamKeep = 5000 // messages remembered as looked at

type spamCache struct {
	mu      sync.Mutex
	replyTo map[string]string // message ID → its Reply-To address
}

func (d *Dashboard) contactSpamPath() string {
	return filepath.Join(d.cfg.SitesDir, ".contact-spam.json")
}

// blockedSenders reads .spam-senders: addresses and @domains, a line each.
func (d *Dashboard) blockedSenders() map[string]bool {
	b, err := os.ReadFile(filepath.Join(d.cfg.SitesDir, ".spam-senders"))
	if err != nil {
		return nil
	}
	out := map[string]bool{}
	for _, l := range strings.Split(string(b), "\n") {
		if l = strings.ToLower(strings.TrimSpace(l)); l != "" && !strings.HasPrefix(l, "#") {
			out[l] = true
		}
	}
	return out
}

func blocked(list map[string]bool, addr string) bool {
	if addr == "" || len(list) == 0 {
		return false
	}
	_, domain, _ := strings.Cut(addr, "@")
	return list[addr] || list["@"+domain]
}

// contactSite is the website a contact form message came from, or "".
func contactSite(from string) string {
	_, after, ok := strings.Cut(strings.ToLower(from), "contact-form@")
	if !ok {
		return ""
	}
	return strings.TrimRight(after, "> \"")
}

func address(s string) string {
	if a, err := netmail.ParseAddress(s); err == nil {
		return strings.ToLower(a.Address)
	}
	return ""
}

// contactSpam says whether a contact form message from host looks like
// spam, and why.
func contactSpam(host string, m mail.Message, junkFrom map[string]bool) (bool, string) {
	if strings.HasPrefix(m.Subject, "[Possible spam]") {
		return true, "marked when it came in"
	}
	if spam, why := site.LooksLikeSpam(host, m.Text); spam {
		return true, strings.Join(why, ", ")
	}
	if a := address(m.ReplyTo); a != "" && junkFrom[a] {
		return true, "its sender's other messages are in Junk"
	}
	return false, ""
}

// fileContactSpam puts the contact form messages that look like spam in
// Junk, and says how many it moved.
func (d *Dashboard) fileContactSpam(box *mail.Box) (int, error) {
	if d.cfg.SitesDir == "" {
		return 0, nil
	}
	msgs, err := box.List()
	if err != nil {
		return 0, err
	}
	var st contactSpamState
	if b, err := os.ReadFile(d.contactSpamPath()); err == nil {
		json.Unmarshal(b, &st)
	}
	checked := map[string]bool{}
	for _, id := range st.Checked {
		checked[id] = true
	}

	block := d.blockedSenders()
	d.spam.mu.Lock()
	if d.spam.replyTo == nil {
		d.spam.replyTo = map[string]string{}
	}
	senderOf := func(id string) string {
		a, ok := d.spam.replyTo[id]
		if !ok {
			m, err := box.Read(id)
			if err != nil {
				return ""
			}
			a = address(m.ReplyTo)
			d.spam.replyTo[id] = a
		}
		return a
	}
	junkFrom := map[string]bool{}
	var blockedIDs []string // looked at already, but from a blocked sender
	for _, s := range msgs {
		if contactSite(s.From) == "" {
			continue
		}
		switch {
		case s.Folder == mail.Junk:
			if a := senderOf(s.ID); a != "" {
				junkFrom[a] = true
			}
		case checked[s.ID] && len(block) > 0:
			if blocked(block, senderOf(s.ID)) {
				blockedIDs = append(blockedIDs, s.ID)
			}
		}
	}
	d.spam.mu.Unlock()

	moved, changed := 0, false
	for _, id := range blockedIDs {
		if box.Move(id, mail.Junk) == nil {
			moved++
		}
	}
	for _, s := range msgs {
		host := contactSite(s.From)
		if host == "" || checked[s.ID] || s.Sent || s.Error != "" {
			continue
		}
		if s.Folder != mail.Junk {
			m, err := box.Read(s.ID)
			if err != nil {
				continue // not here yet: next time
			}
			spam, why := contactSpam(host, m, junkFrom)
			if !spam && blocked(block, address(m.ReplyTo)) {
				spam, why = true, "its sender is on the blocked list"
			}
			if spam {
				if err := box.Move(s.ID, mail.Junk); err != nil {
					continue
				}
				moved++
				if moved <= 3 {
					d.event("info", fmt.Sprintf("website %s: put %q in Junk as spam (%s)", host, s.Subject, why))
				}
			}
		}
		checked[s.ID] = true
		st.Checked = append(st.Checked, s.ID)
		changed = true
	}
	if len(blockedIDs) > 0 && moved > 0 {
		d.event("info", fmt.Sprintf("websites: put %d contact form message(s) from blocked senders in Junk", len(blockedIDs)))
	}
	if !changed {
		return moved, nil
	}
	if len(st.Checked) > spamKeep {
		st.Checked = st.Checked[len(st.Checked)-spamKeep:]
	}
	b, _ := json.Marshal(st)
	if err := atomicfile.Replace(d.contactSpamPath(), b, 0o600); err != nil {
		return moved, err
	}
	if moved > 3 {
		d.event("info", fmt.Sprintf("websites: put %d contact form messages in Junk as spam; they aren't forwarded", moved))
	}
	return moved, nil
}
