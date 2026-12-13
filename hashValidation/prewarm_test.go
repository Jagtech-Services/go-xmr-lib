package hashValidation

import (
	"context"
	"encoding/hex"
	"sync"
	"testing"
	"time"
)

// Pre-warming: as soon as get_block_template reports next_seed_hash, the pool
// pushes it with NewSeedWithContext so that the daemon holds the current and
// the next seed when the epoch changes. With two seed slots on both sides,
// that push must not hold up or disturb hashing with the current seed, and
// neither seed may be pushed again afterwards.
func TestPrewarmNextSeedKeepsCurrentSeedHashing(t *testing.T) {
	current, next := []byte("seed-current"), []byte("seed-next")
	d := newForkDaemon(t, 2, AlgorithmRX0)
	gate := make(chan struct{}, 1)
	gate <- struct{}{} // the first push (current) goes straight through
	d.mu.Lock()
	d.seedGate = gate
	d.mu.Unlock()
	var release sync.Once
	// Runs before the server is closed, which waits for a held /seed.
	t.Cleanup(func() { release.Do(func() { close(gate) }) })
	v := NewRXVerifier(d.srv.URL)
	if n, err := v.AdoptSeedSlots(context.Background()); err != nil || n != 2 {
		t.Fatalf("AdoptSeedSlots = %d, %v, want 2", n, err)
	}
	mustHash(t, v, "", []byte("share-0"), current)

	// Pre-warm next while its dataset is still being built.
	prewarmed := make(chan error, 1)
	go func() { prewarmed <- v.NewSeedWithContext(context.Background(), next) }()
	waitFor(t, func() bool { return d.seedPosts.Load() == 2 })

	// Shares for the current seed are hashed meanwhile, without waiting for
	// the push of next and without another push of current.
	for i := 0; i < 20; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		input := []byte{byte(i)}
		got, err := v.HashWithContext(ctx, input, current)
		cancel()
		if err != nil {
			t.Fatalf("hash with the current seed during the pre-warm push: %v", err)
		}
		if want := fakeForkHash(AlgorithmRX0, hex.EncodeToString(current), input); hex.EncodeToString(got) != want {
			t.Fatalf("hash with the current seed during the pre-warm push: wrong hash")
		}
	}
	select {
	case err := <-prewarmed:
		t.Fatalf("pre-warm returned (%v) before its push completed", err)
	default:
	}
	release.Do(func() { close(gate) })
	if err := <-prewarmed; err != nil {
		t.Fatalf("pre-warm: %v", err)
	}

	// Across the epoch change, late shares for the old seed and new shares
	// for the next one are both served from the slots already filled.
	for i := 0; i < 10; i++ {
		mustHash(t, v, "", []byte("late"), current)
		mustHash(t, v, "", []byte("new"), next)
	}
	if got := d.seedPosts.Load(); got != 2 {
		t.Fatalf("POST /seed sent %d times, want 2 (current once, next once)", got)
	}
	if err := v.NewSeedWithContext(context.Background(), next); err != nil || d.seedPosts.Load() != 2 {
		t.Fatalf("pre-warming again: err %v, POST /seed %d times, want no new push", err, d.seedPosts.Load())
	}
}

// With the default single slot the verifier forgets the current seed when it
// pushes the next one, so the next share for the current seed pushes it
// again. This is why pre-warming needs SetSeedSlots or AdoptSeedSlots of at
// least 2, and a daemon that holds that many seeds.
func TestPrewarmWithOneSlotPushesCurrentAgain(t *testing.T) {
	current, next := []byte("seed-current"), []byte("seed-next")
	d := newForkDaemon(t, 1, AlgorithmRX0)
	v := NewRXVerifier(d.srv.URL)
	mustHash(t, v, "", []byte("share"), current)
	if err := v.NewSeedWithContext(context.Background(), next); err != nil {
		t.Fatal(err)
	}
	mustHash(t, v, "", []byte("share"), current)
	if got := d.seedPosts.Load(); got != 3 {
		t.Fatalf("POST /seed sent %d times, want 3", got)
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached within 5s")
		}
		time.Sleep(time.Millisecond)
	}
}
