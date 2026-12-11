package handlers

import (
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

func TestPresenceExpiresAfterGraceAndRejoinCancelsExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var p presence
		dave, _ := p.join("dave")
		erin, _ := p.join("erin")
		departures := make(chan struct{}, 2)
		departed := func() { departures <- struct{}{} }

		p.leave(dave, departed)
		if host := p.host(); host != erin {
			t.Fatalf("host = %d, want erin's stream %d", host, erin)
		}
		time.Sleep(presenceGrace - time.Second)
		if got := p.list(); !slices.Equal(got, []string{"dave", "erin"}) {
			t.Fatalf("roster before expiry = %v", got)
		}

		dave, arrived := p.join("dave")
		if arrived {
			t.Fatal("a rejoin during grace was counted as a new arrival")
		}
		p.leave(dave, departed)
		time.Sleep(time.Second)
		synctest.Wait()
		if got := p.list(); !slices.Equal(got, []string{"dave", "erin"}) || len(departures) != 0 {
			t.Fatalf("the old timer changed the roster to %v", got)
		}

		time.Sleep(presenceGrace - time.Second)
		synctest.Wait()
		if got := p.list(); !slices.Equal(got, []string{"erin"}) || len(departures) != 1 {
			t.Errorf("after grace, roster = %v, departures = %d", got, len(departures))
		}
	})
}
