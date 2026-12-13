package freshness

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/lucasreiners/docker-cd/internal/desiredstate"
)

type fakeChecker struct {
	mu                 sync.Mutex
	calls, active, max int
	release            chan struct{}
	result             Comparison
}

func (f *fakeChecker) Compare(ctx context.Context, i *desiredstate.ImageIdentity) Comparison {
	f.mu.Lock()
	f.calls++
	f.active++
	f.max = max(f.max, f.active)
	result := f.result
	f.mu.Unlock()
	defer func() { f.mu.Lock(); f.active--; f.mu.Unlock() }()
	if f.release != nil {
		select {
		case <-f.release:
		case <-ctx.Done():
		}
	}
	return result
}
func waitCheck(t *testing.T, s *Service) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second*5)
	defer cancel()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for s.Snapshot(nil).Checking {
		select {
		case <-ctx.Done():
			t.Fatal("check didn't finish")
		case <-tick.C:
		}
	}
}
func target(id string) Target {
	return Target{Stack: "apps/web", ContainerID: id, Identity: &desiredstate.ImageIdentity{ImageID: "immutable-a", Reference: "nginx:latest"}}
}

func TestServiceDeduplicatesAndDoesNotMisattributeAfterReplacement(t *testing.T) {
	f := &fakeChecker{release: make(chan struct{}), result: Comparison{Status: "differs"}}
	s := NewService(f)
	targets := []Target{target("one"), target("two")}
	if err := s.Start(targets, ""); err != nil {
		t.Fatal(err)
	}
	if s.Snapshot(targets).Results[0].Result.Status != "checking" {
		t.Fatal("missing live state")
	}
	if err := s.Start(targets, ""); err != ErrBusy {
		t.Fatal("duplicate job allowed", err)
	}
	close(f.release)
	waitCheck(t, s)
	if f.calls != 1 || s.Snapshot(targets).Results[1].Result.Status != "differs" {
		t.Fatal("not deduplicated")
	}
	targets[0].Identity.ImageID = "immutable-b"
	if s.Snapshot(targets).Results[0].Result.Status != "not_checked" {
		t.Fatal("old observation applied to new image")
	}
	if len(s.Snapshot(targets[:1]).Results) != 1 {
		t.Fatal("removed target resurrected")
	}
}
func TestServiceConcurrencyCancellationAndExpiry(t *testing.T) {
	f := &fakeChecker{release: make(chan struct{}), result: Comparison{Status: "matches"}}
	s := NewService(f)
	var targets []Target
	for i := 0; i < 12; i++ {
		v := target(fmt.Sprint(i))
		v.Identity.ImageID = fmt.Sprint(i)
		targets = append(targets, v)
	}
	if err := s.Start(targets, ""); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		f.mu.Lock()
		active := f.active
		f.mu.Unlock()
		if active == 4 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("workers did not start", active)
		}
		time.Sleep(time.Millisecond)
	}
	s.Cancel()
	waitCheck(t, s)
	if f.max != 4 {
		t.Fatal("unbounded concurrency", f.max)
	}
	for _, r := range s.Snapshot(targets).Results {
		if r.Result.Status != "failed" || r.Result.Reason != "check_cancelled" {
			t.Fatal(r)
		}
	}
	s.mu.Lock()
	k := key(targets[0])
	s.cache[k] = Result{Comparison: Comparison{Status: "differs"}, CheckedAt: time.Now().Add(-time.Hour), ExpiresAt: time.Now().Add(-time.Minute)}
	s.mu.Unlock()
	if !s.Snapshot(targets).Results[0].Result.Stale {
		t.Fatal("expiry not represented")
	}
}
func TestServiceKeepsDatedResultOnFailedRecheck(t *testing.T) {
	f := &fakeChecker{result: Comparison{Status: "failed", Reason: "registry_unavailable"}}
	s := NewService(f)
	targets := []Target{target("one")}
	old := time.Now().Add(-time.Minute)
	s.cache[key(targets[0])] = Result{Comparison: Comparison{Status: "differs"}, CheckedAt: old, ExpiresAt: time.Now().Add(time.Minute)}
	if err := s.Start(targets, ""); err != nil {
		t.Fatal(err)
	}
	waitCheck(t, s)
	r := s.Snapshot(targets).Results[0].Result
	if r.Status != "failed" || !r.Stale || r.Previous == nil || r.Previous.Status != "differs" || !r.PreviousCheckedAt.Equal(old) {
		t.Fatalf("lost previous comparison or called failed lookup current: %+v", r)
	}
}

func TestServiceRechecksImmediatelyAndKeepsLastComparisonWhenInconclusive(t *testing.T) {
	f := &fakeChecker{result: Comparison{Status: "matches"}}
	s := NewService(f)
	targets := []Target{target("one")}
	check := func() Result {
		t.Helper()
		if err := s.Start(targets, ""); err != nil {
			t.Fatal(err)
		}
		waitCheck(t, s)
		return s.Snapshot(targets).Results[0].Result
	}
	first := check()
	f.mu.Lock()
	f.result = Comparison{Status: "differs"}
	f.mu.Unlock()
	second := check()
	if first.Status != "matches" || second.Status != "differs" || second.Stale || f.calls != 2 {
		t.Fatalf("immediate recheck reused an old result: %+v then %+v after %d lookups", first, second, f.calls)
	}
	for _, inconclusive := range []Comparison{{Status: "unknown", Reason: "running_manifest_unavailable"}, {Status: "failed", Reason: "registry_unavailable"}, {Status: "unknown", Reason: "platform_unavailable"}} {
		f.mu.Lock()
		f.result = inconclusive
		f.mu.Unlock()
		got := check()
		if got.Status != inconclusive.Status || !got.Stale || got.Previous == nil || got.Previous.Status != "differs" || got.PreviousCheckedAt == nil || !got.PreviousCheckedAt.Equal(second.CheckedAt) {
			t.Fatalf("%s lost the last comparison: %+v", inconclusive.Reason, got)
		}
	}
	retry := time.Now().Add(time.Hour)
	f.mu.Lock()
	f.result = Comparison{Status: "failed", Reason: "registry_rate_limited", RetryAt: &retry}
	f.mu.Unlock()
	check()
	before := f.calls
	if got := check(); f.calls != before || got.Reason != "registry_rate_limited" || got.Previous == nil {
		t.Fatalf("rate-limit backoff ignored: %+v", got)
	}
}

func TestServiceReplacingAResultAtCapacityEvictsNothing(t *testing.T) {
	f := &fakeChecker{result: Comparison{Status: "matches"}}
	s := NewService(f)
	targets := []Target{target("one")}
	old := time.Now().Add(-time.Hour)
	s.cache[key(targets[0])] = Result{Comparison: Comparison{Status: "matches"}, CheckedAt: time.Now().Add(-time.Minute)}
	for i := 1; i < CacheLimit; i++ {
		s.cache[fmt.Sprint(i)] = Result{CheckedAt: old}
	}
	if err := s.Start(targets, ""); err != nil {
		t.Fatal(err)
	}
	waitCheck(t, s)
	if len(s.cache) != CacheLimit {
		t.Fatal("recheck evicted an unrelated result", len(s.cache))
	}
	other := target("two")
	other.Identity.ImageID = "immutable-new"
	if err := s.Start([]Target{other}, ""); err != nil {
		t.Fatal(err)
	}
	waitCheck(t, s)
	if _, kept := s.cache[key(targets[0])]; len(s.cache) != CacheLimit || !kept {
		t.Fatal("new result at capacity must evict only the oldest", len(s.cache))
	}
}
