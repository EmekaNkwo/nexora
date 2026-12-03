package bus

import (
	"sync"
	"testing"
	"time"
)

func fixedNow() time.Time { return time.UnixMilli(1000) }

func TestPublishAssignsSeqAndAt(t *testing.T) {
	b := New(fixedNow)
	var got []Envelope
	b.Subscribe(func(e Envelope) { got = append(got, e) })
	b.Publish("a", 1)
	b.Publish("b", 2)
	if len(got) != 2 || got[0].Seq != 1 || got[1].Seq != 2 || got[0].At != 1000 || got[1].Name != "b" {
		t.Fatalf("got %+v", got)
	}
	if b.Seq() != 2 {
		t.Fatalf("Seq() = %d", b.Seq())
	}
}

func TestPanickingListenerIsIsolated(t *testing.T) {
	b := New(fixedNow)
	b.Subscribe(func(Envelope) { panic("boom") })
	called := false
	b.Subscribe(func(Envelope) { called = true })
	b.Publish("x", nil)
	if !called {
		t.Fatal("second listener not called after first panicked")
	}
}

func TestUnsubscribeDuringDispatch(t *testing.T) {
	b := New(fixedNow)
	var unsub func()
	count := 0
	unsub = b.Subscribe(func(Envelope) { count++; unsub() })
	b.Subscribe(func(Envelope) { b.Subscribe(func(Envelope) {}) }) // subscribing mid-dispatch must not corrupt iteration
	b.Publish("x", nil)
	b.Publish("x", nil)
	if count != 1 {
		t.Fatalf("count = %d", count)
	}
}

func TestConcurrentPublishSeqUnique(t *testing.T) {
	b := New(time.Now)
	var mu sync.Mutex
	seen := map[uint64]bool{}
	b.Subscribe(func(e Envelope) { mu.Lock(); seen[e.Seq] = true; mu.Unlock() })
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				b.Publish("x", j)
			}
		}()
	}
	wg.Wait()
	if len(seen) != 5000 {
		t.Fatalf("unique seqs = %d", len(seen))
	}
}
