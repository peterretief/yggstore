package mail

import (
	"bytes"
	"encoding/json"
	netmail "net/mail"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/peterretief/yggstore/internal/atomicfile"
)

// A mailbox that takes mail for several domains can keep each domain's
// mail in a folder of its own, named after the domain (example.net, say),
// by the address it was delivered to. The domains are listed in
// .yggstore/domain-folders.json, {"domains": ["example.net", ...]}; mail
// for any other domain stays in the Inbox. Mail already in the Inbox is
// sorted the same way once, when a domain is added (SortInbox).

const domainFoldersFile = "domain-folders.json"

type domainFolders struct {
	Domains []string `json:"domains"`
	// Sorted are the domains whose mail already in the Inbox was moved.
	Sorted []string `json:"sorted,omitempty"`
}

func (b *Box) loadDomainFolders() domainFolders {
	var d domainFolders
	data, _ := os.ReadFile(filepath.Join(b.Dir, metaDir, domainFoldersFile))
	json.Unmarshal(data, &d)
	for i, s := range d.Domains {
		d.Domains[i] = strings.ToLower(strings.TrimSpace(s))
	}
	return d
}

// DomainFolders are the domains with a folder of their own.
func (b *Box) DomainFolders() []string { return b.loadDomainFolders().Domains }

// SetDomainFolders gives each of domains its own folder.
func (b *Box) SetDomainFolders(domains []string) error {
	d := b.loadDomainFolders()
	d.Domains = nil
	for _, s := range domains {
		s = strings.ToLower(strings.TrimSpace(s))
		if s != "" && validFolderName(s) && !slices.Contains(d.Domains, s) {
			d.Domains = append(d.Domains, s)
		}
	}
	os.MkdirAll(filepath.Join(b.Dir, metaDir), 0o700)
	data, _ := json.MarshalIndent(d, "", "  ")
	return atomicfile.Replace(filepath.Join(b.Dir, metaDir, domainFoldersFile), append(data, '\n'), 0o600)
}

func validFolderName(s string) bool {
	return !strings.HasPrefix(s, ".") && !strings.ContainsAny(s, "/\\\"*%:\r\n") && s != "new" && s != "cur" && s != "tmp"
}

// deliveredDomain is the domain of the address a message was delivered to.
func deliveredDomain(raw []byte) string {
	m, err := netmail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return ""
	}
	addr := strings.TrimSpace(m.Header.Get("Delivered-To"))
	if a, err := netmail.ParseAddress(addr); err == nil {
		addr = a.Address
	}
	_, domain, ok := strings.Cut(strings.ToLower(addr), "@")
	if !ok {
		return ""
	}
	return domain
}

// LocalFolder holds mail that came to an address inside the group: a box
// person's local address (kath@local.4) or an internal twin
// (anna@example.internal), which nobody outside the group can write to.
const LocalFolder = "Local"

// insideDomain says whether domain is one only the group's people write
// to: a box's local domain (local.N) or one under .internal.
func insideDomain(domain string) bool {
	return strings.HasPrefix(domain, "local.") || strings.HasSuffix(domain, ".internal")
}

// domainFolder is the folder a message belongs in by its domain, or "":
// LocalFolder for mail from inside the group.
func (d domainFolders) folderFor(raw []byte) string {
	dom := deliveredDomain(raw)
	if insideDomain(dom) {
		return LocalFolder
	}
	if slices.Contains(d.Domains, dom) && validFolderName(dom) {
		return dom
	}
	return ""
}

// SortInbox moves the mail in the Inbox for a domain with its own folder
// into that folder, once per domain. It returns how many it moved.
func (b *Box) SortInbox() (int, error) {
	d := b.loadDomainFolders()
	var todo []string
	for _, s := range d.Domains {
		if !slices.Contains(d.Sorted, s) {
			todo = append(todo, s)
		}
	}
	if len(todo) == 0 {
		return 0, nil
	}
	entries, err := b.Folder(Inbox)
	if err != nil {
		return 0, err
	}
	moved := 0
	for _, e := range entries {
		raw, err := b.Raw(e.ID)
		if err != nil {
			continue
		}
		dom := deliveredDomain(raw)
		if !slices.Contains(todo, dom) {
			continue
		}
		if !slices.ContainsFunc(b.Folders(), func(f string) bool { return strings.EqualFold(f, dom) }) {
			if err := b.CreateFolder(dom); err != nil {
				return moved, err
			}
		}
		if err := b.Move(e.ID, dom); err != nil {
			return moved, err
		}
		moved++
	}
	unlock := b.lock()
	defer unlock()
	d = b.loadDomainFolders()
	for _, s := range todo {
		if !slices.Contains(d.Sorted, s) {
			d.Sorted = append(d.Sorted, s)
		}
	}
	data, _ := json.MarshalIndent(d, "", "  ")
	return moved, atomicfile.Replace(filepath.Join(b.Dir, metaDir, domainFoldersFile), append(data, '\n'), 0o600)
}
