package hashValidation

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// forkDaemon mimics the Jagtech fork of randomx-service: several seed slots
// with least-recently-used eviction, and a RandomX variant chosen per request
// and confirmed in the response.
type forkDaemon struct {
	mu     sync.Mutex
	slots  int
	seeds  []string // hex, most recently used first
	def    string
	legacy bool // ignore RandomX-Algorithm, like a daemon that predates it
	// seedGate, if set (under mu), holds every POST /seed until it can
	// receive from it, like a dataset build in progress.
	seedGate  chan struct{}
	seedPosts atomic.Int64
	hashes    atomic.Int64
	srv       *httptest.Server
}

func fakeForkHash(algorithm, seedHex string, input []byte) string {
	sum := sha256.Sum256([]byte(algorithm + "|" + seedHex + "|" + string(input)))
	return hex.EncodeToString(sum[:])
}

func newForkDaemon(t *testing.T, slots int, def string) *forkDaemon {
	t.Helper()
	d := &forkDaemon{slots: slots, def: def}
	mux := http.NewServeMux()
	mux.HandleFunc("/seed", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		d.seedPosts.Add(1)
		d.mu.Lock()
		gate := d.seedGate
		d.mu.Unlock()
		if gate != nil {
			<-gate
		}
		d.mu.Lock()
		d.touchLocked(hex.EncodeToString(b), true)
		d.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/hash", func(w http.ResponseWriter, r *http.Request) {
		input, _ := io.ReadAll(r.Body)
		d.mu.Lock()
		defer d.mu.Unlock()
		if len(d.seeds) == 0 {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		algorithm := d.def
		if h := r.Header.Get("RandomX-Algorithm"); h != "" && !d.legacy {
			if h != AlgorithmRX0 && h != AlgorithmRX2 {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			algorithm = h
		}
		seed := r.Header.Get("RandomX-Seed")
		if !d.touchLocked(seed, false) {
			w.WriteHeader(http.StatusUnprocessableEntity)
			return
		}
		if !d.legacy {
			w.Header().Set("RandomX-Algorithm", algorithm)
		}
		d.hashes.Add(1)
		_, _ = w.Write([]byte(fakeForkHash(algorithm, seed, input)))
	})
	mux.HandleFunc("/info", func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		defer d.mu.Unlock()
		info := map[string]any{
			"randomx_service": "v1.1.0",
			"algorithm":       d.def,
			"threads":         2,
			"seed":            nil,
			"hashes":          d.hashes.Load(),
		}
		if len(d.seeds) > 0 {
			info["seed"] = d.seeds[0]
		}
		if !d.legacy {
			info["algorithms"] = []string{AlgorithmRX0, AlgorithmRX2}
			info["seeds"] = d.seeds
			info["seed_slots"] = d.slots
		}
		_ = json.NewEncoder(w).Encode(info)
	})
	d.srv = httptest.NewServer(mux)
	t.Cleanup(d.srv.Close)
	return d
}

// touchLocked marks seed as most recently used. If it is not held, it is added
// (evicting the least recently used one) when add is set.
func (d *forkDaemon) touchLocked(seed string, add bool) bool {
	for i, s := range d.seeds {
		if s == seed {
			copy(d.seeds[1:i+1], d.seeds[:i])
			d.seeds[0] = seed
			return true
		}
	}
	if !add {
		return false
	}
	d.seeds = append([]string{seed}, d.seeds...)
	if len(d.seeds) > d.slots {
		d.seeds = d.seeds[:d.slots]
	}
	return true
}

// restart drops every seed, as a daemon restart does.
func (d *forkDaemon) restart() {
	d.mu.Lock()
	d.seeds = nil
	d.mu.Unlock()
}

func mustHash(t *testing.T, v *RXVerifier, algorithm string, input, seed []byte) []byte {
	t.Helper()
	var (
		h   []byte
		err error
	)
	if algorithm == "" {
		h, err = v.HashWithContext(context.Background(), input, seed)
	} else {
		h, err = v.HashAlgorithmWithContext(context.Background(), algorithm, input, seed)
	}
	if err != nil {
		t.Fatalf("hash(%q, seed %q): %v", algorithm, seed, err)
	}
	return h
}

func TestSeedSlotsAvoidRepeatedSeedPosts(t *testing.T) {
	a, b := []byte("seed-a"), []byte("seed-b")

	t.Run("two slots: alternating seeds are pushed once each", func(t *testing.T) {
		d := newForkDaemon(t, 2, AlgorithmRX0)
		v := NewRXVerifier(d.srv.URL)
		if n, err := v.AdoptSeedSlots(context.Background()); err != nil || n != 2 || v.SeedSlots() != 2 {
			t.Fatalf("AdoptSeedSlots = %d, %v (SeedSlots %d), want 2", n, err, v.SeedSlots())
		}
		for i := 0; i < 20; i++ {
			mustHash(t, v, "", []byte("x"), a)
			mustHash(t, v, "", []byte("x"), b)
		}
		if got := d.seedPosts.Load(); got != 2 {
			t.Fatalf("POST /seed sent %d times, want 2", got)
		}
		if got := v.CurrentSeed(); !bytes.Equal(got, b) {
			t.Fatalf("CurrentSeed = %q, want the most recently pushed seed %q", got, b)
		}
	})

	t.Run("one slot (the default): every switch pushes", func(t *testing.T) {
		d := newForkDaemon(t, 1, AlgorithmRX0)
		v := NewRXVerifier(d.srv.URL)
		for i := 0; i < 5; i++ {
			mustHash(t, v, "", []byte("x"), a)
			mustHash(t, v, "", []byte("x"), b)
		}
		if got := d.seedPosts.Load(); got != 10 {
			t.Fatalf("POST /seed sent %d times, want 10", got)
		}
	})

	t.Run("upstream daemon reports no slot count", func(t *testing.T) {
		d := newForkDaemon(t, 1, AlgorithmRX0)
		d.legacy = true
		v := NewRXVerifier(d.srv.URL)
		v.SetSeedSlots(8)
		if n, err := v.AdoptSeedSlots(context.Background()); err != nil || n != 1 {
			t.Fatalf("AdoptSeedSlots = %d, %v, want 1", n, err)
		}
	})
}

// The verifier forgets seeds in push order while the daemon evicts by last
// use, and a verifier may be told about more slots than the daemon has. Either
// way a request for a seed the daemon dropped must heal itself.
func TestSeedSlotDisagreementHeals(t *testing.T) {
	d := newForkDaemon(t, 2, AlgorithmRX0)
	v := NewRXVerifier(d.srv.URL)
	v.SetSeedSlots(4) // more than the daemon really has
	seeds := [][]byte{[]byte("s1"), []byte("s2"), []byte("s3"), []byte("s4")}
	for round := 0; round < 3; round++ {
		for _, seed := range seeds {
			got := mustHash(t, v, "", []byte("in"), seed)
			want := fakeForkHash(AlgorithmRX0, hex.EncodeToString(seed), []byte("in"))
			if hex.EncodeToString(got) != want {
				t.Fatalf("round %d seed %q: wrong hash", round, seed)
			}
		}
	}
}

// After a daemon restart every worker finds out at once that its seed is gone.
// Each seed must be pushed again exactly once, and no call may fail. Tracking
// a single reseed counter for all seeds would let a push of one seed
// masquerade as the push another goroutine was waiting for.
func TestRestartWithSeveralSeedsRepushesEachOnce(t *testing.T) {
	d := newForkDaemon(t, 3, AlgorithmRX0)
	v := NewRXVerifier(d.srv.URL)
	v.SetSeedSlots(3)
	seeds := [][]byte{[]byte("seed-1"), []byte("seed-2"), []byte("seed-3")}

	storm := func() {
		t.Helper()
		var wg sync.WaitGroup
		errs := make(chan error, 300)
		for g := 0; g < 30; g++ {
			wg.Add(1)
			go func(g int) {
				defer wg.Done()
				for i := 0; i < 10; i++ {
					seed := seeds[(g+i)%len(seeds)]
					if _, err := v.HashWithContext(context.Background(), []byte("in"), seed); err != nil {
						errs <- fmt.Errorf("seed %q: %w", seed, err)
					}
				}
			}(g)
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatal(err)
		}
	}

	storm()
	if got := d.seedPosts.Load(); got != 3 {
		t.Fatalf("POST /seed sent %d times before the restart, want 3", got)
	}
	d.restart()
	storm()
	if got := d.seedPosts.Load(); got != 6 {
		t.Fatalf("POST /seed sent %d times in total, want 6 (each seed once more after the restart)", got)
	}
}

func TestHashAlgorithmSelection(t *testing.T) {
	seed := []byte("seed")
	seedHex := hex.EncodeToString(seed)
	input := []byte("input")

	t.Run("per call", func(t *testing.T) {
		d := newForkDaemon(t, 3, AlgorithmRX0)
		v := NewRXVerifier(d.srv.URL)
		for _, alg := range []string{AlgorithmRX0, AlgorithmRX2} {
			got := hex.EncodeToString(mustHash(t, v, alg, input, seed))
			if want := fakeForkHash(alg, seedHex, input); got != want {
				t.Fatalf("%s: got %s, want %s", alg, got, want)
			}
		}
		// No choice: the daemon's default.
		got := hex.EncodeToString(mustHash(t, v, "", input, seed))
		if want := fakeForkHash(AlgorithmRX0, seedHex, input); got != want {
			t.Fatalf("default: got %s, want %s", got, want)
		}
		if posts := d.seedPosts.Load(); posts != 1 {
			t.Fatalf("POST /seed sent %d times, want 1: both variants share a seed", posts)
		}
	})

	t.Run("SetAlgorithm applies to HashWithContext and Hash", func(t *testing.T) {
		d := newForkDaemon(t, 3, AlgorithmRX0)
		v := NewRXVerifier(d.srv.URL)
		if err := v.SetAlgorithm(AlgorithmRX2); err != nil {
			t.Fatal(err)
		}
		want := fakeForkHash(AlgorithmRX2, seedHex, input)
		if got := hex.EncodeToString(mustHash(t, v, "", input, seed)); got != want {
			t.Fatalf("HashWithContext: got %s, want %s", got, want)
		}
		h, err := v.Hash(input, seed)
		if err != nil || hex.EncodeToString(h) != want {
			t.Fatalf("Hash: got %x, %v", h, err)
		}
		if err := v.SetAlgorithm(""); err != nil || v.Algorithm() != "" {
			t.Fatalf("SetAlgorithm(\"\") = %v, Algorithm() = %q", err, v.Algorithm())
		}
	})

	t.Run("unknown variant never reaches the wire", func(t *testing.T) {
		d := newForkDaemon(t, 3, AlgorithmRX0)
		v := NewRXVerifier(d.srv.URL)
		for _, alg := range []string{"", "rx/1", "RX/2", "rx/wow"} {
			if _, err := v.HashAlgorithmWithContext(context.Background(), alg, input, seed); !errors.Is(err, ErrUnknownAlgorithm) {
				t.Fatalf("HashAlgorithmWithContext(%q) = %v, want ErrUnknownAlgorithm", alg, err)
			}
		}
		if err := v.SetAlgorithm("rx/1"); !errors.Is(err, ErrUnknownAlgorithm) {
			t.Fatalf("SetAlgorithm(rx/1) = %v, want ErrUnknownAlgorithm", err)
		}
		if n := d.seedPosts.Load() + d.hashes.Load(); n != 0 {
			t.Fatalf("%d requests were sent", n)
		}
	})

	// The dangerous case for the fork: a daemon that predates the header
	// ignores it and returns its rx/0 hash with a 200.
	t.Run("daemon that ignores the header is refused", func(t *testing.T) {
		d := newForkDaemon(t, 1, AlgorithmRX0)
		d.legacy = true
		v := NewRXVerifier(d.srv.URL)
		for _, alg := range []string{AlgorithmRX2, AlgorithmRX0} {
			h, err := v.HashAlgorithmWithContext(context.Background(), alg, input, seed)
			if !errors.Is(err, ErrAlgorithmMismatch) || h != nil {
				t.Fatalf("%s against a legacy daemon = %x, %v; want nil, ErrAlgorithmMismatch", alg, h, err)
			}
		}
		// With no choice made the legacy daemon keeps working as before.
		mustHash(t, v, "", input, seed)
	})
}

func TestCheckAlgorithmWithSelection(t *testing.T) {
	cases := []struct {
		name       string
		daemonDef  string
		legacy     bool
		chosen     string
		want       string
		wantErr    bool
		errMention string
	}{
		{"default matches", AlgorithmRX0, false, "", AlgorithmRX0, false, ""},
		{"default differs", AlgorithmRX0, false, "", AlgorithmRX2, true, "defaults to"},
		{"daemon started with -algo rx/2", AlgorithmRX2, false, "", AlgorithmRX2, false, ""},
		{"chosen and offered", AlgorithmRX0, false, AlgorithmRX2, AlgorithmRX2, false, ""},
		{"chosen differs from want", AlgorithmRX0, false, AlgorithmRX0, AlgorithmRX2, true, "verifier is set to"},
		{"legacy daemon cannot select", AlgorithmRX0, true, AlgorithmRX2, AlgorithmRX2, true, "does not select"},
		{"legacy daemon cannot confirm even its own variant", AlgorithmRX0, true, AlgorithmRX0, AlgorithmRX0, true, "does not select"},
		{"legacy daemon, no choice", AlgorithmRX0, true, "", AlgorithmRX0, false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := newForkDaemon(t, 1, tc.daemonDef)
			d.legacy = tc.legacy
			v := NewRXVerifier(d.srv.URL)
			if err := v.SetAlgorithm(tc.chosen); err != nil {
				t.Fatal(err)
			}
			err := v.CheckAlgorithm(context.Background(), tc.want)
			if tc.wantErr != (err != nil) {
				t.Fatalf("CheckAlgorithm = %v, wantErr %v", err, tc.wantErr)
			}
			if err != nil && (!errors.Is(err, ErrAlgorithmMismatch) || !strings.Contains(err.Error(), tc.errMention)) {
				t.Fatalf("CheckAlgorithm = %v, want ErrAlgorithmMismatch mentioning %q", err, tc.errMention)
			}
		})
	}
}

// The exact body the fork's GET /info produces: for 1.1.0 before and after
// seeding, and for 1.2.0 the example of its doc/API.md.
func TestInfoParsesForkFields(t *testing.T) {
	bodies := []string{`{
	"randomx_service": "v1.1.0",
	"algorithm": "rx/0",
	"algorithms": ["rx/0", "rx/2"],
	"threads": 2,
	"seed": null,
	"seeds": [],
	"seed_slots": 3,
	"hashes": 0
}
`, `{
	"randomx_service": "v1.1.0",
	"algorithm": "rx/0",
	"algorithms": ["rx/0", "rx/2"],
	"threads": 2,
	"seed": "74657374206b657920303031",
	"seeds": ["74657374206b657920303031", "74657374206b657920303030"],
	"seed_slots": 3,
	"hashes": 12
}
`, `{
	"randomx_service": "v1.2.0",
	"build": "v1.2.0",
	"randomx": "v2.0.1-24-g9d3e606",
	"algorithm": "rx/0",
	"algorithms": ["rx/0", "rx/2"],
	"threads": 2,
	"mode": "full-memory",
	"flags": 110,
	"seed": "74657374206b657920303030",
	"seeds": ["74657374206b657920303030"],
	"seed_slots": 3,
	"slots": [
		{"slot": 0, "state": "ready", "seed": "74657374206b657920303030"},
		{"slot": 1, "state": "building", "seed": "74657374206b657920303031"},
		{"slot": 2, "state": "empty", "seed": null}
	],
	"builds": 1,
	"last_build_ms": 15873,
	"queued_hashes": 0,
	"abandoned_requests": 0,
	"hashes": 1
}
`}
	var body atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, body.Load().(string))
	}))
	defer srv.Close()
	v := NewRXVerifier(srv.URL)

	body.Store(bodies[0])
	info, err := v.InfoWithContext(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if info.Seed != "" || len(info.Seeds) != 0 || info.SeedSlots != 3 || !info.Supports(AlgorithmRX2) || !info.Supports(AlgorithmRX0) || info.Supports("rx/1") {
		t.Fatalf("unseeded info parsed as %+v", info)
	}

	body.Store(bodies[1])
	info, err = v.InfoWithContext(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if info.Seed != "74657374206b657920303031" || len(info.Seeds) != 2 || info.Seeds[1] != "74657374206b657920303030" || info.Hashes != 12 {
		t.Fatalf("seeded info parsed as %+v", info)
	}
	// 1.1.0 reports none of the 1.2.0 fields, so they are empty.
	want := &ValidatorInfo{
		RandomxService: "v1.1.0",
		Algorithm:      AlgorithmRX0,
		Algorithms:     []string{AlgorithmRX0, AlgorithmRX2},
		Threads:        2,
		Seed:           "74657374206b657920303031",
		Seeds:          []string{"74657374206b657920303031", "74657374206b657920303030"},
		SeedSlots:      3,
		Hashes:         12,
	}
	if !reflect.DeepEqual(info, want) {
		t.Fatalf("1.1.0 info parsed as\n%+v\nwant\n%+v", info, want)
	}

	body.Store(bodies[2])
	info, err = v.InfoWithContext(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want = &ValidatorInfo{
		RandomxService: "v1.2.0",
		Build:          "v1.2.0",
		RandomX:        "v2.0.1-24-g9d3e606",
		Algorithm:      AlgorithmRX0,
		Algorithms:     []string{AlgorithmRX0, AlgorithmRX2},
		Threads:        2,
		Mode:           ModeFullMemory,
		Flags:          110,
		Seed:           "74657374206b657920303030",
		Seeds:          []string{"74657374206b657920303030"},
		SeedSlots:      3,
		Slots: []SlotInfo{
			{Slot: 0, State: SlotReady, Seed: "74657374206b657920303030"},
			{Slot: 1, State: SlotBuilding, Seed: "74657374206b657920303031"},
			{Slot: 2, State: SlotEmpty},
		},
		Builds:            1,
		LastBuildMs:       15873,
		QueuedHashes:      0,
		AbandonedRequests: 0,
		Hashes:            1,
	}
	if !reflect.DeepEqual(info, want) {
		t.Fatalf("1.2.0 info parsed as\n%+v\nwant\n%+v", info, want)
	}

	// The example has both of its last counters at 0. The same body from a
	// daemon in light mode that has hashes waiting and has dropped some.
	busy := strings.NewReplacer(
		`"mode": "full-memory"`, `"mode": "light"`,
		`"flags": 110`, `"flags": 10`,
		`"queued_hashes": 0`, `"queued_hashes": 7`,
		`"abandoned_requests": 0`, `"abandoned_requests": 3`,
	).Replace(bodies[2])
	body.Store(busy)
	info, err = v.InfoWithContext(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want.Mode, want.Flags, want.QueuedHashes, want.AbandonedRequests = ModeLight, 10, 7, 3
	if !reflect.DeepEqual(info, want) {
		t.Fatalf("busy 1.2.0 info parsed as\n%+v\nwant\n%+v", info, want)
	}
}

func TestSetSeedSlotsShrinksAndClamps(t *testing.T) {
	d := newForkDaemon(t, 3, AlgorithmRX0)
	v := NewRXVerifier(d.srv.URL)
	v.SetSeedSlots(3)
	for _, s := range []string{"a", "b", "c"} {
		mustHash(t, v, "", []byte("x"), []byte(s))
	}
	v.SetSeedSlots(0)
	if v.SeedSlots() != 1 {
		t.Fatalf("SeedSlots = %d, want 1", v.SeedSlots())
	}
	if got := v.CurrentSeed(); string(got) != "c" {
		t.Fatalf("CurrentSeed = %q, want c", got)
	}
	// "a" is no longer tracked, so it is pushed again.
	mustHash(t, v, "", []byte("x"), []byte("a"))
	if got := d.seedPosts.Load(); got != 4 {
		t.Fatalf("POST /seed sent %d times, want 4", got)
	}
	v.SetCurrentSeed(nil)
	if v.CurrentSeed() != nil {
		t.Fatal("SetCurrentSeed(nil) did not clear the cache")
	}
}
