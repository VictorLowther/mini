package agent

import (
	"sync"
	"testing"
)

// The window changes the mode on its canvas thread while the gate reads it on
// the agent goroutine. Run this under the race detector: a plain string field
// here fails the repo's only gate.
func TestModeValueSwitchesWhileItIsRead(t *testing.T) {
	c := Config{Mode: NewModeValue("confirm")}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for j := 0; j < 1000; j++ {
				c.Mode.Set("yolo")
			}
		}()
		go func() {
			defer wg.Done()
			for j := 0; j < 1000; j++ {
				_ = c.Mode.Get()
			}
		}()
	}
	wg.Wait()
	if got := c.Mode.Get(); got != "yolo" {
		t.Fatalf("mode = %q, want yolo", got)
	}
}

func TestModeValueZeroValueIsEmpty(t *testing.T) {
	var m ModeValue
	if got := m.Get(); got != "" {
		t.Fatalf("zero mode = %q, want empty", got)
	}
}
