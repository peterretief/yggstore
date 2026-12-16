package idle

import "testing"

func TestParseStat(t *testing.T) {
	total, idle, ok := parseStat("cpu  100 0 50 800 50 0 0 0 0 0\ncpu0 1 2 3\n")
	if !ok || total != 1000 || idle != 850 {
		t.Fatalf("got %d %d %v", total, idle, ok)
	}
	if _, _, ok := parseStat("nonsense"); ok {
		t.Fatal("parsed nonsense")
	}
}

func TestFirstCallNotIdle(t *testing.T) {
	if _, _, ok := readStat(); !ok {
		t.Skip("no /proc/stat")
	}
	var s Sampler
	if s.Idle() {
		t.Fatal("first call says idle with nothing to compare")
	}
}
