package idempotency

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestBegin_FirstCallClaimsAndProcesses(t *testing.T) {
	s := NewStore()
	rec, isNew, err := s.Begin("key-1", "hash-a")
	if err != nil {
		t.Fatalf("Begin failed: %v", err)
	}
	if !isNew {
		t.Fatal("expected the first call for a key to be new")
	}
	rec.Complete(200, []byte(`{"ok":true}`))
}

func TestBegin_RetryAfterCompletionReplaysStoredResponse(t *testing.T) {
	s := NewStore()
	rec, isNew, err := s.Begin("key-1", "hash-a")
	if err != nil || !isNew {
		t.Fatalf("expected the first Begin to be new, err=%v", err)
	}
	rec.Complete(201, []byte(`{"id":"pay_1"}`))

	replay, isNew, err := s.Begin("key-1", "hash-a")
	if err != nil {
		t.Fatalf("Begin failed: %v", err)
	}
	if isNew {
		t.Fatal("expected a retry with the same key to not be new")
	}
	if err := replay.Wait(context.Background()); err != nil {
		t.Fatalf("Wait failed on an already-completed record: %v", err)
	}
	if replay.StatusCode != 201 || string(replay.Body) != `{"id":"pay_1"}` {
		t.Fatalf("expected the exact original response to be replayed, got status=%d body=%s", replay.StatusCode, replay.Body)
	}
}

func TestBegin_DifferentBodySameKeyIsAConflict(t *testing.T) {
	s := NewStore()
	rec, _, err := s.Begin("key-1", "hash-a")
	if err != nil {
		t.Fatalf("Begin failed: %v", err)
	}
	rec.Complete(200, []byte(`{}`))

	if _, _, err := s.Begin("key-1", "hash-b"); err != ErrKeyReusedWithDifferentBody {
		t.Fatalf("expected ErrKeyReusedWithDifferentBody, got %v", err)
	}
}

// TestBegin_ConcurrentDuplicatesResultInExactlyOneClaim is the core claim
// of this package: N goroutines racing to Begin the exact same key must
// result in exactly one of them processing for real. The rest must wait
// and receive the identical response the one real claim produced.
func TestBegin_ConcurrentDuplicatesResultInExactlyOneClaim(t *testing.T) {
	const concurrency = 50
	s := NewStore()

	var claims int64
	var wg sync.WaitGroup
	results := make([]int, concurrency)

	for i := 0; i < concurrency; i++ {
		idx := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec, isNew, err := s.Begin("key-1", "hash-a")
			if err != nil {
				t.Errorf("Begin failed: %v", err)
				return
			}
			if isNew {
				atomic.AddInt64(&claims, 1)
				// Simulate real processing work, wide enough that every
				// other goroutine is guaranteed to have called Begin and
				// be waiting before this completes.
				time.Sleep(100 * time.Millisecond)
				rec.Complete(201, []byte(`{"id":"pay_1"}`))
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			if err := rec.Wait(ctx); err != nil {
				t.Errorf("Wait failed: %v", err)
				return
			}
			results[idx] = rec.StatusCode
		}()
	}
	wg.Wait()

	if claims != 1 {
		t.Fatalf("expected exactly 1 goroutine to claim and process the key, got %d", claims)
	}
	for i, status := range results {
		if status != 201 {
			t.Fatalf("goroutine %d got status %d, expected every caller to see the same result (201)", i, status)
		}
	}
}
