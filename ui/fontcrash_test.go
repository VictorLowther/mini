package ui

import (
	"testing"

	"fyne.io/fyne/v2/test"
)

// Tool output can carry private-use glyphs from a Nerd Font. Their fallback face
// has a cross-stream kerx table; go-text/typesetting v0.3.5 indexed pos[-1] when
// shaping it, which took the window down on the next card rewrite. Every card
// rewrite measures this same RichText, so keep the measurement here.
func TestMonospaceCardMeasuresPrivateUseGlyphs(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()

	rt := monoRT([]string{"\ue027\ue056"})
	rt.Refresh()
	if size := rt.MinSize(); size.Width <= 0 || size.Height <= 0 {
		t.Fatalf("private-use glyphs measured as %v", size)
	}
}
