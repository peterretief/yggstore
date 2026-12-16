package repair

import "testing"

func TestIsMail(t *testing.T) {
	for name, want := range map[string]bool{
		"mail": true, "mail-kept-0a1b": true, "mail-sent-0a1b": true,
		"mailing-list.pdf": false, "photo.jpg": false, "": false,
	} {
		if isMail(name) != want {
			t.Errorf("isMail(%q) = %v", name, !want)
		}
	}
}
