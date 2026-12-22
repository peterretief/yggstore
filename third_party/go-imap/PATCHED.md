# go-imap v1.2.1, patched for yggstore

A copy of github.com/emersion/go-imap v1.2.1 (MIT, see LICENSE), used
through a `replace` in yggstore's go.mod, with one change:

- `BodyStructure.Format` (message.go) writes a multipart message's parts
  one after the other, with no space between them, as RFC 3501's grammar
  has it (`body-type-mpart = 1*body SP media-subtype`). v1.2.1 put a space
  between them; Outlook for Android and iOS then can't read the structure
  and shows every multipart message as "This message has no content".
  Dovecot writes them without the space.

Nothing else is changed. Drop this copy and the replace if go-imap v1 gets
the fix upstream.
