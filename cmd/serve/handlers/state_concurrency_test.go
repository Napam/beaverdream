package handlers_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Napam/beaverdream/cmd/serve/handlers"
)

// Visitor ops read, then write. Other writers commit between those two steps
// when the world's writes come from many goroutines, and a deferred
// transaction that read before such a commit cannot upgrade to a write. No
// op may fail because of that: every one is accepted or refused for a reason.
func TestVisitorOpsSurviveConcurrentWriters(t *testing.T) {
	h, queries := setup(t)
	h.NoStateCooldown()
	declareState(t, queries, `{
		"capital": {"op": "counter", "scope": "visitor", "per_hour": 1000000, "max": 1000000}
	}`)
	ctx := context.Background()

	const (
		visitors    = 8
		opsEach     = 60
		otherWriter = 4
	)
	var (
		wg      sync.WaitGroup
		failed  atomic.Int64
		okCount atomic.Int64
		stop    = make(chan struct{})
		bgWG    sync.WaitGroup
		firstMu sync.Mutex
		first   string
	)

	for w := range otherWriter {
		bgWG.Add(1)
		go func() {
			defer bgWG.Done()
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
				}
				query := fmt.Sprintf(
					`INSERT INTO shared_state (key, value) VALUES ('noise%d', '%d')
					 ON CONFLICT(key) DO UPDATE SET value = excluded.value`, w, i)
				if err := h.ExecForTest(ctx, query); err != nil {
					t.Errorf("background write: %v", err)
					return
				}
				// Page loads and journal rows arrive in bursts, not in a
				// tight loop that starves every other writer.
				time.Sleep(time.Millisecond)
			}
		}()
	}

	for v := range visitors {
		id := fmt.Sprintf("%032x", v+1)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range opsEach {
				req := httptest.NewRequest(http.MethodPost, "/state/capital?add=1", nil)
				req.Header.Set("Accept", "application/json")
				req = handlers.WithTestPrincipal(req, id, "dave", false, true)
				req = withURLParam(req, "key", "capital")
				rec := httptest.NewRecorder()
				h.SetState(rec, req)
				switch {
				case rec.Code == http.StatusOK:
					okCount.Add(1)
				case rec.Code >= 500 || strings.Contains(rec.Body.String(), `"failed"`):
					failed.Add(1)
					firstMu.Lock()
					if first == "" {
						first = fmt.Sprintf("%d %s", rec.Code, rec.Body.String())
					}
					firstMu.Unlock()
				}
			}
		}()
	}
	wg.Wait()
	close(stop)
	bgWG.Wait()

	if n := failed.Load(); n > 0 {
		t.Fatalf("%d of %d ops failed (first: %s), %d accepted",
			n, visitors*opsEach, first, okCount.Load())
	}
	if got := okCount.Load(); got != visitors*opsEach {
		t.Fatalf("accepted %d ops, want %d", got, visitors*opsEach)
	}
}
