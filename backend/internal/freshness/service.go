package freshness

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"sync"
	"time"

	"github.com/lucasreiners/docker-cd/internal/desiredstate"
)

const (
	CacheLimit   = 4096
	ResultTTL    = 10 * time.Minute
	checkTimeout = 2 * time.Minute
)

var ErrBusy = errors.New("an image freshness check is already running")
var ErrLimit = errors.New("too many images for one freshness check")

type Target struct {
	Stack       string
	ContainerID string
	Identity    *desiredstate.ImageIdentity
	Unavailable bool
}
type Result struct {
	Comparison
	CheckedAt         time.Time   `json:"checkedAt"`
	ExpiresAt         time.Time   `json:"expiresAt"`
	Stale             bool        `json:"stale"`
	Previous          *Comparison `json:"previous,omitempty"`
	PreviousCheckedAt *time.Time  `json:"previousCheckedAt,omitempty"`
}
type Record struct {
	Stack          string                      `json:"stack"`
	ContainerID    string                      `json:"containerId"`
	ImageID        string                      `json:"imageId"`
	Reference      string                      `json:"reference"`
	TargetDigest   string                      `json:"targetDigest"`
	TargetPlatform *desiredstate.ImagePlatform `json:"targetPlatform,omitempty"`
	Result         Result                      `json:"result"`
}
type Snapshot struct {
	Checking  bool     `json:"checking"`
	Stack     string   `json:"stack"`
	Total     int      `json:"total"`
	Completed int      `json:"completed"`
	Results   []Record `json:"results"`
}
type Checker interface {
	Compare(context.Context, *desiredstate.ImageIdentity) Comparison
}

// Service runs one bounded metadata-only job at a time. No Docker mutation or
// reconciliation cancellation interface is available to this service.
type Service struct {
	mu               sync.Mutex
	checker          Checker
	cache            map[string]Result
	pending          map[string]bool
	cancel           context.CancelFunc
	stack            string
	total, completed int
}

func NewService(checker Checker) *Service {
	return &Service{checker: checker, cache: make(map[string]Result), pending: make(map[string]bool)}
}
func key(t Target) string {
	if t.Identity == nil || t.Unavailable {
		return ""
	}
	i := t.Identity
	data, _ := json.Marshal([]any{i.ImageID, i.Reference, i.Platform, i.Status, i.PreferredRepositoryDigest})
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
func (s *Service) Start(targets []Target, stack string) error {
	if len(targets) > CacheLimit {
		return ErrLimit
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancel != nil {
		return ErrBusy
	}
	unique := make(map[string]Target)
	for _, t := range targets {
		if k := key(t); k != "" {
			i := *t.Identity
			if i.Platform != nil {
				p := *i.Platform
				i.Platform = &p
			}
			if i.PreferredRepositoryDigest != nil {
				d := *i.PreferredRepositoryDigest
				i.PreferredRepositoryDigest = &d
			}
			i.RepositoryDigests = append([]desiredstate.RepositoryDigest{}, i.RepositoryDigests...)
			t.Identity = &i
			unique[k] = t
		}
	}
	if len(unique) > 512 {
		return ErrLimit
	}
	ctx, cancel := context.WithTimeout(context.Background(), checkTimeout)
	s.cancel = cancel
	s.stack = stack
	s.total = len(unique)
	s.completed = 0
	for k := range unique {
		s.pending[k] = true
	}
	go s.run(ctx, unique)
	return nil
}
func (s *Service) run(ctx context.Context, targets map[string]Target) {
	jobs := make(chan string)
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for k := range jobs {
				s.mu.Lock()
				old, exists := s.cache[k]
				s.mu.Unlock()
				var comparison Comparison
				now := time.Now().UTC()
				if exists && old.RetryAt != nil && now.Before(*old.RetryAt) {
					s.mu.Lock()
					delete(s.pending, k)
					s.completed++
					s.mu.Unlock()
					continue
				}
				if ctx.Err() != nil {
					comparison = Comparison{Status: "failed", Reason: "check_cancelled"}
				} else {
					comparison = s.checker.Compare(ctx, targets[k].Identity)
				}
				if ctx.Err() != nil {
					comparison = Comparison{Status: "failed", Reason: "check_cancelled"}
				}
				now = time.Now().UTC()
				result := Result{Comparison: comparison, CheckedAt: now, ExpiresAt: now.Add(ResultTTL)}
				if comparison.Status != "matches" && comparison.Status != "differs" && exists {
					if old.Status == "matches" || old.Status == "differs" {
						previous := old.Comparison
						stamp := old.CheckedAt
						result.Previous = &previous
						result.PreviousCheckedAt = &stamp
					} else {
						result.Previous = old.Previous
						result.PreviousCheckedAt = old.PreviousCheckedAt
					}
				}
				s.mu.Lock()
				if _, replacing := s.cache[k]; !replacing && len(s.cache) >= CacheLimit {
					s.evict()
				}
				s.cache[k] = result
				delete(s.pending, k)
				s.completed++
				s.mu.Unlock()
			}
		}()
	}
	for k := range targets {
		jobs <- k
	}
	close(jobs)
	wg.Wait()
	s.mu.Lock()
	s.cancel()
	s.cancel = nil
	clear(s.pending)
	s.mu.Unlock()
}
func (s *Service) Cancel() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancel != nil {
		s.cancel()
	}
}
func (s *Service) evict() {
	var oldest string
	var at time.Time
	for k, v := range s.cache {
		if oldest == "" || v.CheckedAt.Before(at) {
			oldest, at = k, v.CheckedAt
		}
	}
	delete(s.cache, oldest)
}
func (s *Service) Snapshot(targets []Target) Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := Snapshot{Checking: s.cancel != nil, Stack: s.stack, Total: s.total, Completed: s.completed, Results: []Record{}}
	for _, t := range targets {
		r := Record{Stack: t.Stack, ContainerID: t.ContainerID, Result: Result{Comparison: Comparison{Status: "not_checked"}}}
		if i := t.Identity; i != nil {
			r.ImageID = i.ImageID
			r.Reference = i.Reference
			r.TargetPlatform = i.Platform
			if i.PreferredRepositoryDigest != nil {
				r.TargetDigest = i.PreferredRepositoryDigest.Digest
			}
		}
		k := key(t)
		if v, ok := s.cache[k]; ok {
			r.Result = v
			r.Result.Stale = time.Now().After(v.ExpiresAt) || (v.Status != "matches" && v.Status != "differs")
		}
		if s.pending[k] {
			r.Result.Status = "checking"
			r.Result.Stale = true
		}
		if t.Unavailable {
			r.Result = Result{Comparison: Comparison{Status: "unknown", Reason: "runtime_unavailable"}, Stale: true}
		}
		if t.Identity == nil {
			r.Result = Result{Comparison: Comparison{Status: "unknown", Reason: "running_identity_unavailable"}, Stale: true}
		}
		out.Results = append(out.Results, r)
	}
	sort.Slice(out.Results, func(i, j int) bool {
		a, b := out.Results[i], out.Results[j]
		if a.Stack != b.Stack {
			return a.Stack < b.Stack
		}
		return a.ContainerID < b.ContainerID
	})
	return out
}
