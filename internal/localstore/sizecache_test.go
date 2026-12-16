package localstore

import "testing"

func TestStatsCachedAcrossPutAndDelete(t *testing.T) {
	s := New(t.TempDir())
	if _, err := s.PutOwned([]byte("one"), "w"); err != nil {
		t.Fatal(err)
	}
	if n, b, _ := s.Stats(); n != 1 || b != 3 { // fills the cache
		t.Fatalf("after one put: %d shards, %d bytes", n, b)
	}
	h, err := s.PutOwned([]byte("second"), "w")
	if err != nil {
		t.Fatal(err)
	}
	if n, b, _ := s.Stats(); n != 2 || b != 9 { // cache plus the put
		t.Fatalf("after two puts: %d shards, %d bytes", n, b)
	}
	if err := s.DeleteOwned(h, "w"); err != nil {
		t.Fatal(err)
	}
	if n, b, _ := s.Stats(); n != 1 || b != 3 { // counted again
		t.Fatalf("after delete: %d shards, %d bytes", n, b)
	}
}
