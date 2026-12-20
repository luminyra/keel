package keel

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// overlapStore fails when two appends overlap, as a store numbering
// entries with MAX(seq)+1 would.
type overlapStore struct {
	*MemoryStore
	inflight atomic.Int32
	overlaps atomic.Int32
}

func (o *overlapStore) Append(ctx context.Context, session string, entries ...Entry) error {
	if o.inflight.Add(1) > 1 {
		o.overlaps.Add(1)
	}
	defer o.inflight.Add(-1)
	time.Sleep(time.Millisecond)
	return o.MemoryStore.Append(ctx, session, entries...)
}

func TestCommitsAreSerialized(t *testing.T) {
	st := &overlapStore{MemoryStore: NewMemoryStore()}
	s := &Session{agent: &Agent{}, id: "s1", store: st, subs: map[int]func(Event){}}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if err := s.commit(t.Context(), Entry{Kind: KindCustom}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n := st.overlaps.Load(); n > 0 {
		t.Errorf("%d appends overlapped", n)
	}
	stored, _ := st.Load(t.Context(), "s1")
	if !slices.EqualFunc(stored, s.Entries(), func(a, b Entry) bool { return a.ID == b.ID }) {
		t.Error("the store and the session log differ in order")
	}
}
