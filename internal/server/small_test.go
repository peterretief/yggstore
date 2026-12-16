package server

import "testing"

func TestIsRaspberryPi(t *testing.T) {
	for model, want := range map[string]bool{
		"Raspberry Pi 3 Model B Rev 1.2\x00": true,
		"Raspberry Pi 400 Rev 1.0\x00":       true,
		"":                                   false,
		"HP t630 Thin Client":                false,
	} {
		if got := isRaspberryPi(model); got != want {
			t.Errorf("%q: %v, want %v", model, got, want)
		}
	}
}
