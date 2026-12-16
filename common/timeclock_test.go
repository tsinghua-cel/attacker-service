package common

import (
	"testing"
	"time"
)

func TestTimeClock(t *testing.T) {
	// Create a new clock
	clock := NewTimeClock()
	defer clock.Stop()

	listener := clock.AddListener()
	for i := 0; i < 2; i++ {
		clock.ResetTarget(10 * time.Millisecond)
		select {
		case <-listener:
		case <-time.After(time.Second):
			t.Fatal("timer did not notify listener")
		}
	}
}
