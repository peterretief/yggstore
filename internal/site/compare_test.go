package site

// Measures this log-and-replay store on the same work as the threads
// backend (github.com/peterretief/yggthreads, `yggthreads bench`), so the
// two can be compared. It runs only when given a workload:
//
//	yggthreads workload -patients 2000 -out work.jsonl
//	YGGTHREADS_WORKLOAD=work.jsonl go test ./internal/site -run TestCompareThreads -v -timeout 60m
//
// The hospital's rules (one patient a bed, procedures only while admitted)
// are SQL triggers here, as a developer would write them for this store.

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const hospitalSchema = `
CREATE TABLE names (name TEXT PRIMARY KEY, parent TEXT NOT NULL, kind TEXT NOT NULL, title TEXT, status TEXT NOT NULL DEFAULT '');
CREATE INDEX names_parent ON names (parent, status);
CREATE INDEX names_kind ON names (kind, status);
CREATE TABLE events (id TEXT PRIMARY KEY, node TEXT NOT NULL, at TEXT NOT NULL, t INTEGER NOT NULL, by TEXT NOT NULL, form TEXT NOT NULL, fields TEXT NOT NULL);
CREATE INDEX events_node ON events (node, t);
CREATE INDEX events_t ON events (t);
CREATE VIRTUAL TABLE events_words USING fts5(text, tokenize = 'unicode61 remove_diacritics 2');
CREATE TRIGGER events_fts AFTER INSERT ON events
BEGIN INSERT INTO events_words (rowid, text) VALUES (NEW.rowid, NEW.form || ' ' || NEW.by || ' ' || NEW.node || ' ' || NEW.fields); END;
CREATE TABLE roles (name TEXT NOT NULL, person TEXT NOT NULL, role TEXT NOT NULL, PRIMARY KEY (name, person));
-- One patient a bed.
CREATE TRIGGER one_a_bed BEFORE INSERT ON names
WHEN NEW.kind = 'patient' AND EXISTS (SELECT 1 FROM names WHERE parent = NEW.parent AND status = 'admitted')
BEGIN SELECT RAISE(ABORT, 'the bed has a patient'); END;
-- Procedures and discharge only while admitted.
CREATE TRIGGER while_admitted BEFORE INSERT ON events
WHEN NEW.form IN ('procedure', 'discharge') AND (SELECT status FROM names WHERE name = NEW.node) IS NOT 'admitted'
BEGIN SELECT RAISE(ABORT, 'not admitted'); END;
`

const hospitalEntries = `
-- kind: new
INSERT INTO names (name, parent, kind, title, status) VALUES (:node, :at, :kind, :title, :status);
INSERT INTO events (id, node, at, t, by, form, fields) VALUES (:entry_id, :node, :at, :entry_time, :by, :form, :fields);

-- kind: act
INSERT INTO events (id, node, at, t, by, form, fields) VALUES (:entry_id, :node, :at, :entry_time, :by, :form, :fields);
UPDATE names SET status = :status WHERE name = :node AND :status != '';

-- kind: role
INSERT INTO events (id, node, at, t, by, form, fields) VALUES (:entry_id, :node, :at, :entry_time, :by, :form, :fields);
INSERT OR REPLACE INTO roles (name, person, role) VALUES (:node, :person, :role);
`

// The parts of a yggthreads workload line used here.
type work struct {
	By      string            `json:"by"`
	Form    string            `json:"form"`
	Fields  map[string]string `json:"fields"`
	Time    time.Time         `json:"time"`
	Late    bool              `json:"late"`
	Entries []struct {
		Node   string            `json:"node"`
		From   string            `json:"from"`
		Kind   string            `json:"kind"`
		Title  string            `json:"title"`
		Fields map[string]string `json:"fields"`
		Sets   map[string]string `json:"sets"`
	} `json:"entries"`
}

// asEntry is a workload line as this store's kind and fields.
func (w work) asEntry() (string, map[string]any) {
	e := w.Entries[0]
	b, _ := json.Marshal(e.Fields)
	f := map[string]any{"node": e.Node, "at": e.From, "kind": e.Kind, "title": e.Title, "status": e.Sets["status"],
		"by": w.By, "form": w.Form, "fields": string(b), "person": w.Fields["person"], "role": w.Fields["role"]}
	switch {
	case e.Kind != "":
		return "new", f
	case w.Form == "give-role":
		return "role", f
	}
	return "act", f
}

func fileSize(paths ...string) int64 {
	var n int64
	for _, p := range paths {
		if fi, err := os.Stat(p); err == nil {
			n += fi.Size()
		}
	}
	return n
}

func TestCompareThreads(t *testing.T) {
	path := os.Getenv("YGGTHREADS_WORKLOAD")
	if path == "" {
		t.Skip("YGGTHREADS_WORKLOAD not set")
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	var all []work
	dec := json.NewDecoder(bufio.NewReader(f))
	for dec.More() {
		var w work
		if err := dec.Decode(&w); err != nil {
			t.Fatal(err)
		}
		all = append(all, w)
	}
	f.Close()

	s, err := parseSiteSQL(hospitalSchema, hospitalEntries)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	d, err := openSiteData(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer d.close()
	row := func(what string, v any) { fmt.Printf("  %-46s %v\n", what, v) }
	fmt.Println("log-and-replay store (yggstore internal/site)")

	// 1. Writes, each readable at once (recorded, then replayed).
	var late []Entry
	n, lateSeq := 0, int64(0)
	start := time.Now()
	for _, w := range all {
		kind, fields := w.asEntry()
		if w.Late {
			lateSeq++
			late = append(late, Entry{ID: fmt.Sprintf("box-w/%d", lateSeq), Node: "box-w", Seq: lateSeq,
				Time: w.Time.UnixMilli(), Kind: kind, Fields: fields})
			continue
		}
		if _, err := d.record("web-a", kind, fields, w.Time); err != nil {
			t.Fatal(err)
		}
		if err := d.replay(s); err != nil {
			t.Fatal(err)
		}
		n++
		if n%2000 == 0 {
			fmt.Fprintf(os.Stderr, "  ... %d written, %v\n", n, time.Since(start).Round(time.Millisecond))
		}
	}
	took := time.Since(start)
	row("entries written (rules checked, readable at once)", n)
	row("  time", took.Round(time.Millisecond))
	row("  per entry", (took / time.Duration(n)).Round(time.Microsecond))
	refused := func() int {
		r, err := d.query(`SELECT count(*) FROM _entries WHERE status = 'refused'`, nil, 1)
		if err != nil {
			t.Fatal(err)
		}
		return int(r.Rows[0][0].(int64))
	}
	if x := refused(); x != 0 {
		r, _ := d.query(`SELECT id, error FROM _entries WHERE status = 'refused' LIMIT 3`, nil, 3)
		t.Fatalf("%d entries turned down: %v", x, r.Rows)
	}

	// 2. The same questions as the threads backend's, each with the count
	// its search gives too.
	q := func(name string, qs ...string) {
		ds := make([]time.Duration, 51)
		for i := range ds {
			start := time.Now()
			for _, x := range qs {
				if _, err := d.query(x, nil, 100); err != nil {
					t.Fatal(err)
				}
			}
			ds[i] = time.Since(start)
		}
		slices.Sort(ds)
		row(name, ds[25].Round(time.Microsecond))
	}
	fmt.Println("  queries (median of 51)")
	ward := `node = 'x.y' OR (node >= 'x.y.' AND node < 'x.y/')`
	q("    20 newest entries in ward x.y",
		`SELECT count(*) FROM events WHERE `+ward,
		`SELECT * FROM events WHERE `+ward+` ORDER BY t DESC LIMIT 20`)
	q("    word search 'bloods' in ward x.y",
		`SELECT count(*) FROM events e JOIN events_words w ON w.rowid = e.rowid WHERE events_words MATCH '"bloods"*' AND (`+ward+`)`,
		`SELECT e.* FROM events e JOIN events_words w ON w.rowid = e.rowid WHERE events_words MATCH '"bloods"*' AND (`+ward+`) ORDER BY e.t DESC LIMIT 20`)
	q("    who is in bed x.y.z3 now", `SELECT title, status FROM names WHERE parent = 'x.y.z3' AND status = 'admitted'`)
	q("    patients by status in the hospital", `SELECT status, count(*) FROM names WHERE kind = 'patient' AND name >= 'x.' AND name < 'x/' GROUP BY status`)

	// 3. A box back after time offline: its entries arrive late.
	start = time.Now()
	fresh, err := d.add(late, time.Now())
	if err == nil {
		err = d.replay(s)
	}
	if err != nil {
		t.Fatal(err)
	}
	row(fmt.Sprintf("late entries taken in (%d, from the past)", len(fresh)), time.Since(start).Round(time.Microsecond))
	if x := refused(); x != 0 {
		r, _ := d.query(`SELECT id, error FROM _entries WHERE status = 'refused' LIMIT 3`, nil, 3)
		t.Errorf("after the late entries, %d turned down: %v", x, r.Rows)
	}
	inBeds := func() string {
		r, err := d.query(`SELECT parent, title FROM names WHERE status = 'admitted' AND parent IN ('x.y.z3', 'x.w.z3', 'x.w.z5') ORDER BY parent`, nil, 10)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprint(r.Rows)
	}
	after := inBeds()

	// 4. Cold start: read.db built again from the whole log.
	start = time.Now()
	d.mu.Lock()
	err = d.rebuildLocked(s)
	d.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	row(fmt.Sprintf("rebuilt from all %d entries", n+len(late)), time.Since(start).Round(time.Millisecond))
	if again := inBeds(); again != after {
		t.Fatalf("rebuilt: %s, before: %s", again, after)
	}
	fmt.Println("  in beds x.w.z3, x.w.z5, x.y.z3:", after)

	// 5. Size; a box for one ward still needs all of it.
	logB := fileSize(filepath.Join(dir, "log.db"), filepath.Join(dir, "log.db-wal"))
	readB := fileSize(filepath.Join(dir, "read.db"), filepath.Join(dir, "read.db-wal"))
	row("log (the entries)", fmt.Sprintf("%.1f MB", float64(logB)/(1<<20)))
	row("read.db (can be rebuilt)", fmt.Sprintf("%.1f MB", float64(readB)/(1<<20)))
	row("one ward (x.y) alone", "the whole log: entries aren't split by name")
	lines := 0
	for _, l := range strings.Split(hospitalSchema+hospitalEntries, "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "--") {
			lines++
		}
	}
	row("lines of SQL written for the app", lines)
}
