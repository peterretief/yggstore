package files

import "testing"

func TestMargin(t *testing.T) {
	for _, c := range []struct {
		data    int
		present []string
		want    int
	}{
		{6, []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j"}, 4}, // 6+4 on ten machines
		{6, []string{"a", "a", "b", "b", "c", "c", "d", "d", "e", "e"}, 2}, // two a machine
		{6, []string{"a", "a", "b", "b", "c", "c", "d", "e"}, 1},           // two parts gone
		{6, []string{"a", "a", "b", "c", "d", "e", "f"}, 0},                // a goes and it is lost
		{6, []string{"a", "b", "c", "d", "e"}, -1},                         // lost now
		{4, []string{"a", "b", "c", "d", "e", "f"}, 2},                     // 4+2
		{2, []string{"a", "b"}, 0},                                         // 2+2, two parts gone
	} {
		if got := Margin(c.data, c.present); got != c.want {
			t.Errorf("Margin(%d, %v) = %d, want %d", c.data, c.present, got, c.want)
		}
	}
}
