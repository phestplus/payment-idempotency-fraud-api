// Package idempotency makes payment processing safe to retry.
//
// A client on a flaky network has no way to know whether a request it
// never got a response for actually succeeded, so it has to retry. Without
// idempotency handling, a retried "charge this card" request is a second
// charge. The fix used here, and used by real payment APIs like Stripe, is
// an idempotency key supplied by the client: the same key on a retry
// returns the exact response the original request produced, instead of
// processing the payment again.
//
// The harder case is a duplicate that arrives while the original request
// is still being processed, a genuine race, not a sequential retry. This
// store handles both with one mechanism: the first request to see a key
// claims it and processes for real; every other request for that same key,
// whether it arrives one millisecond or five minutes later, waits for the
// claim to complete and then replays its stored response.
package idempotency

import (
	"context"
	"errors"
	"sync"
)

var (
	// ErrKeyReusedWithDifferentBody signals a real bug class: a client
	// reusing an idempotency key for a genuinely different request. That's
	// not a safe retry, it's almost certainly a client-side mistake (e.g.
	// a key generated once and accidentally reused across requests), and
	// silently processing it either way would hide the bug.
	ErrKeyReusedWithDifferentBody = errors.New("idempotency: key reused with a different request body")
)

type Record struct {
	RequestHash string
	StatusCode  int
	Body        []byte
	done        chan struct{}
}

// Wait blocks until the request that claimed this record has completed, or
// ctx is canceled first.
func (r *Record) Wait(ctx context.Context) error {
	select {
	case <-r.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Complete stores the outcome and unblocks every caller waiting on Wait.
// Only the goroutine that received isNew=true from Begin should call this.
func (r *Record) Complete(statusCode int, body []byte) {
	r.StatusCode = statusCode
	r.Body = append([]byte(nil), body...)
	close(r.done)
}

type Store struct {
	mu      sync.Mutex
	records map[string]*Record
}

func NewStore() *Store {
	return &Store{records: make(map[string]*Record)}
}

// Begin claims key for processing. If it's genuinely new, it returns a
// fresh record and isNew=true, the caller must process the request and
// call Complete. If the key already exists, it returns the existing
// record and isNew=false, the caller should Wait on it and replay its
// response instead of processing anything.
//
// Claiming the key and creating the record happen under the same lock, so
// two goroutines racing to Begin the same new key can never both get
// isNew=true, exactly one of them does the real work.
func (s *Store) Begin(key, requestHash string) (rec *Record, isNew bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if existing, ok := s.records[key]; ok {
		if existing.RequestHash != requestHash {
			return nil, false, ErrKeyReusedWithDifferentBody
		}
		return existing, false, nil
	}

	rec = &Record{RequestHash: requestHash, done: make(chan struct{})}
	s.records[key] = rec
	return rec, true, nil
}
