package main

import "testing"

func TestSafeTerminalTextRemovesControlAndFormatCharacters(t *testing.T) {
	if got, want := safeTerminalText("TV\x1b[31m\n‮"), "TV?[31m??"; got != want {
		t.Fatalf("safeTerminalText() = %q, want %q", got, want)
	}
	if got, want := safeTerminalText("Wohnzimmer Apple TV (4K)"), "Wohnzimmer Apple TV (4K)"; got != want {
		t.Fatalf("safeTerminalText() changed a plain name: %q, want %q", got, want)
	}
}
