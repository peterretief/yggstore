package mailbridge

import (
	"bufio"
	"fmt"
	"net"
	"regexp"
	"strings"
	"testing"
	"time"
)

// Two shapes Outlook couldn't read: Gmail's (parts with no
// Content-Transfer-Encoding) and an invoice (an attachment with no
// Content-Type parameters, and a bare disposition).
const (
	gmailShaped   = "From: P <p@example.com>\r\nTo: me@example.org\r\nSubject: test\r\nMessage-ID: <g1@example.com>\r\nMIME-Version: 1.0\r\nContent-Type: multipart/alternative; boundary=\"b1\"\r\n\r\n--b1\r\nContent-Type: text/plain; charset=\"UTF-8\"\r\n\r\ntest 2\r\n\r\n--b1\r\nContent-Type: text/html; charset=\"UTF-8\"\r\n\r\n<div>test 2</div>\r\n\r\n--b1--\r\n"
	invoiceShaped = "From: S <s@example.com>\r\nTo: me@example.org\r\nSubject: Invoice\r\nMessage-ID: <i1@example.com>\r\nMIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=\"b2\"\r\n\r\n--b2\r\nContent-Type: text/html\r\nContent-Disposition: inline\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n<p>Hello</p>\r\n--b2\r\nContent-Type: application/pdf\r\nContent-Transfer-Encoding: base64\r\nContent-Disposition: attachment; filename=inv.pdf\r\n\r\nJVBERi0xLjQK\r\n--b2--\r\n"
)

// BODYSTRUCTURE follows RFC 3501's grammar: an encoding for every part,
// never an empty parameter list.
func TestStructureIsStrict(t *testing.T) {
	f := setup(t)
	c, err := net.Dial("tcp", f.imap)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	r := bufio.NewReader(c)
	c.SetDeadline(time.Now().Add(10 * time.Second))
	read := func(tag string) string {
		var b strings.Builder
		for {
			l, err := r.ReadString('\n')
			b.WriteString(l)
			if err != nil || strings.HasPrefix(l, tag+" ") || (tag == "+" && strings.HasPrefix(l, "+")) {
				return b.String()
			}
		}
	}
	read("*")
	cmd := func(tag, s string) string { fmt.Fprintf(c, "%s %s\r\n", tag, s); return read(tag) }
	cmd("a", `LOGIN me@example.org "`+f.b.Password+`"`)
	for i, m := range []string{gmailShaped, invoiceShaped} {
		fmt.Fprintf(c, "p%d APPEND INBOX {%d}\r\n", i, len(m))
		read("+")
		fmt.Fprintf(c, "%s\r\n", m)
		read(fmt.Sprintf("p%d", i))
	}
	cmd("s", "SELECT INBOX")
	resp := cmd("f", "UID FETCH 2:3 (BODYSTRUCTURE)")
	got := regexp.MustCompile(`BODYSTRUCTURE .*`).FindAllString(resp, -1)
	if len(got) != 2 {
		t.Fatalf("structures: %q\n%s", got, resp)
	}
	for _, bs := range got {
		if strings.Contains(bs, "()") || regexp.MustCompile(`NIL NIL NIL [0-9]`).MatchString(bs) {
			t.Errorf("not RFC 3501: %s", bs)
		}
	}
	for _, bs := range got {
		if strings.Contains(bs, "NIL) (") {
			t.Errorf("a space between a multipart's parts (Outlook's app can't read it): %s", bs)
		}
	}
	for _, want := range []string{`NIL NIL NIL NIL)("text" "html"`, `("text" "plain" ("charset" "UTF-8") NIL NIL "7bit"`, `("text" "html" ("charset" "us-ascii") NIL NIL "quoted-printable"`, `("application" "pdf" ("name" "inv.pdf") NIL NIL "base64"`} {
		if !strings.Contains(strings.Join(got, "\n"), want) {
			t.Errorf("missing %s in\n%s", want, strings.Join(got, "\n"))
		}
	}
}
