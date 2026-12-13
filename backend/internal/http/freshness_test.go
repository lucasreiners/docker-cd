package handler

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/image"
	"github.com/gin-gonic/gin"
	"github.com/lucasreiners/docker-cd/internal/config"
	"github.com/lucasreiners/docker-cd/internal/desiredstate"
	"github.com/lucasreiners/docker-cd/internal/freshness"
)

type routeChecker struct {
	mu      sync.Mutex
	calls   int
	release chan struct{}
	result  freshness.Comparison
}

func (c *routeChecker) Compare(ctx context.Context, _ *desiredstate.ImageIdentity) freshness.Comparison {
	c.mu.Lock()
	c.calls++
	c.mu.Unlock()
	if c.release != nil {
		select {
		case <-c.release:
		case <-ctx.Done():
		}
	}
	return c.result
}
func (c *routeChecker) count() int { c.mu.Lock(); defer c.mu.Unlock(); return c.calls }

// freshnessSDK reports each fixture container as owned by its stack and running
// an image whose immutable ID is derived from its reference.
type freshnessSDK struct {
	DockerAPI
	mu     sync.Mutex
	owners map[string][3]string
}

func fixtureImageID(reference string) string {
	return fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(reference)))
}
func (s *freshnessSDK) row(stack, service, reference, state string) desiredstate.ContainerInfo {
	full := fmt.Sprintf("%x", sha256.Sum256([]byte(stack+"/"+service)))
	s.mu.Lock()
	s.owners[full] = [3]string{stack, service, reference}
	s.mu.Unlock()
	return desiredstate.ContainerInfo{ID: full[:12], FullID: full, ComposeProject: "p", Service: service, Image: reference, State: state}
}
func (s *freshnessSDK) ContainerInspect(_ context.Context, id string) (container.InspectResponse, error) {
	s.mu.Lock()
	o := s.owners[id]
	s.mu.Unlock()
	return container.InspectResponse{ContainerJSONBase: &container.ContainerJSONBase{ID: id, Image: fixtureImageID(o[2])}, Config: &container.Config{Image: o[2], Env: []string{"SECRET=env-secret"}, Labels: map[string]string{"com.docker-cd.stack.path": o[0], "com.docker.compose.project": "p", "com.docker.compose.service": o[1]}}}, nil
}
func (s *freshnessSDK) ImageInspectWithRaw(_ context.Context, id string) (image.InspectResponse, []byte, error) {
	return image.InspectResponse{ID: id, Os: "linux", Architecture: "arm64", RepoDigests: []string{"nginx@sha256:" + strings.Repeat("c", 64)}}, []byte("raw-secret"), nil
}

func freshnessFixture(t *testing.T, checker freshness.Checker, paths ...string) (*gin.Engine, *runtimeLister, *freshnessSDK) {
	t.Helper()
	if len(paths) == 0 {
		paths = []string{"apps/web", "infra/cache"}
	}
	runtime, lister, _ := runtimeFixture(paths...)
	sdk := &freshnessSDK{owners: map[string][3]string{}}
	runtime.inspector = sdk
	lister.rows["apps/web"] = []desiredstate.ContainerInfo{sdk.row("apps/web", "web", "nginx:stable", "running"), sdk.row("apps/web", "job", "nginx:stable", "exited")}
	lister.rows["infra/cache"] = []desiredstate.ContainerInfo{sdk.row("infra/cache", "cache", "nginx:stable", "running")}
	router := gin.New()
	registerFreshness(router, runtime, freshness.NewService(checker))
	return router, lister, sdk
}
func freshnessRequest(router *gin.Engine, method, url, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(method, url, strings.NewReader(body)))
	return rec
}
func freshnessSnapshot(t *testing.T, router *gin.Engine) freshness.Snapshot {
	t.Helper()
	rec := freshnessRequest(router, "GET", "/api/image-freshness", "")
	var out freshness.Snapshot
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		t.Fatal("snapshot unavailable", rec.Code, rec.Body)
	}
	return out
}
func waitFreshnessIdle(t *testing.T, router *gin.Engine) freshness.Snapshot {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		out := freshnessSnapshot(t, router)
		if !out.Checking {
			return out
		}
		if time.Now().After(deadline) {
			t.Fatal("check did not finish")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestFreshnessRoutesReportRunningContainersWithoutChecking(t *testing.T) {
	checker := &routeChecker{}
	router, _, _ := freshnessFixture(t, checker)
	rec := freshnessRequest(router, "GET", "/api/image-freshness", "")
	out := freshnessSnapshot(t, router)
	if out.Checking || len(out.Results) != 2 || checker.count() != 0 {
		t.Fatalf("reading started a check or listed stopped containers: %+v", out)
	}
	for i, want := range []string{"apps/web", "infra/cache"} {
		r := out.Results[i]
		if r.Stack != want || r.Result.Status != "not_checked" || r.ImageID != fixtureImageID("nginx:stable") || r.TargetPlatform == nil || r.Reference != "nginx:stable" || r.TargetDigest != "sha256:"+strings.Repeat("c", 64) {
			t.Fatalf("record %d: %+v", i, r)
		}
	}
	for _, secret := range []string{"env-secret", "raw-secret", "FullID", "ComposeProject"} {
		if strings.Contains(rec.Body.String(), secret) {
			t.Fatal("internal data leaked", secret)
		}
	}
}

func TestFreshnessCheckScopeValidationAndConflicts(t *testing.T) {
	checker := &routeChecker{release: make(chan struct{}), result: freshness.Comparison{Status: "differs"}}
	router, _, _ := freshnessFixture(t, checker)
	for body, want := range map[string]int{
		`{"stack":"apps/unknown"}`:                      404,
		`{"stack":"../etc"}`:                            404,
		`{"stack":"apps/web","pull":true}`:              400,
		`{"stack":"apps/web"}{"stack":""}`:              400,
		`{"stack":["apps/web"]}`:                        400,
		`not json`:                                      400,
		`{"stack":"` + strings.Repeat("a", 9000) + `"}`: 400,
	} {
		if rec := freshnessRequest(router, "POST", "/api/image-freshness/check", body); rec.Code != want {
			t.Fatalf("%.40s: status %d, want %d: %s", body, rec.Code, want, rec.Body)
		}
	}
	if checker.count() != 0 || freshnessSnapshot(t, router).Checking {
		t.Fatal("rejected request started a check")
	}
	if rec := freshnessRequest(router, "POST", "/api/image-freshness/check", `{"stack":"apps/web"}`); rec.Code != 202 {
		t.Fatal("scoped check rejected", rec.Code, rec.Body)
	}
	if rec := freshnessRequest(router, "POST", "/api/image-freshness/check", ""); rec.Code != 409 {
		t.Fatal("overlapping check accepted", rec.Code, rec.Body)
	}
	running := freshnessSnapshot(t, router)
	if !running.Checking || running.Stack != "apps/web" || running.Total != 1 {
		t.Fatalf("progress: %+v", running)
	}
	close(checker.release)
	done := waitFreshnessIdle(t, router)
	// Both stacks run the same image, so one stack's comparison answers both.
	for _, r := range done.Results {
		if r.Result.Status != "differs" || r.Result.Stale || r.Result.CheckedAt.IsZero() || !r.Result.ExpiresAt.After(r.Result.CheckedAt) {
			t.Fatalf("result: %+v", r)
		}
	}
	if checker.count() != 1 {
		t.Fatal("identical images compared more than once", checker.count())
	}
}

func TestFreshnessCancelStopsTheCheckAndIsSafeWhenIdle(t *testing.T) {
	checker := &routeChecker{release: make(chan struct{}), result: freshness.Comparison{Status: "matches"}}
	router, _, _ := freshnessFixture(t, checker)
	if rec := freshnessRequest(router, "POST", "/api/image-freshness/cancel", ""); rec.Code != 202 {
		t.Fatal("idle cancel", rec.Code)
	}
	if rec := freshnessRequest(router, "POST", "/api/image-freshness/check", "{}"); rec.Code != 202 {
		t.Fatal("check rejected", rec.Code, rec.Body)
	}
	if rec := freshnessRequest(router, "POST", "/api/image-freshness/cancel", ""); rec.Code != 202 {
		t.Fatal("cancel", rec.Code)
	}
	for _, r := range waitFreshnessIdle(t, router).Results {
		if r.Result.Status != "failed" || r.Result.Reason != "check_cancelled" || !r.Result.Stale {
			t.Fatalf("cancelled check reported a comparison: %+v", r)
		}
	}
}

func TestFreshnessRuntimeFailureIsUnknownAndOversizedChecksAreRefused(t *testing.T) {
	checker := &routeChecker{result: freshness.Comparison{Status: "differs"}}
	router, lister, _ := freshnessFixture(t, checker)
	lister.mu.Lock()
	lister.errors["infra/cache"] = fmt.Errorf("daemon unavailable")
	lister.mu.Unlock()
	if rec := freshnessRequest(router, "POST", "/api/image-freshness/check", ""); rec.Code != 202 {
		t.Fatal("check rejected", rec.Code, rec.Body)
	}
	for _, r := range waitFreshnessIdle(t, router).Results {
		if r.Stack == "infra/cache" && r.Result.Status == "differs" {
			t.Fatalf("unobserved stack reported a difference: %+v", r)
		}
	}

	// Three stacks of distinct images exceed the per-check comparison limit.
	checker = &routeChecker{}
	router, lister, sdk := freshnessFixture(t, checker, "apps/web", "infra/cache", "apps/batch")
	lister.mu.Lock()
	for _, path := range []string{"apps/web", "infra/cache", "apps/batch"} {
		rows := make([]desiredstate.ContainerInfo, 200)
		for i := range rows {
			rows[i] = sdk.row(path, fmt.Sprintf("s%d", i), fmt.Sprintf("nginx:%s-%d", path[len(path)-3:], i), "running")
		}
		lister.rows[path] = rows
	}
	lister.mu.Unlock()
	rec := freshnessRequest(router, "POST", "/api/image-freshness/check", "")
	if rec.Code != 422 || checker.count() != 0 || freshnessSnapshot(t, router).Checking {
		t.Fatal("oversized check accepted", rec.Code, rec.Body)
	}
	if rec := freshnessRequest(router, "POST", "/api/image-freshness/check", `{"stack":"apps/web"}`); rec.Code != 202 {
		t.Fatal("scoped check within the limit refused", rec.Code, rec.Body)
	}
	waitFreshnessIdle(t, router)
}

func TestFreshnessRoutesFollowConfigurationAndCapability(t *testing.T) {
	_, l, store := runtimeFixture("apps/web")
	for _, enabled := range []bool{true, false} {
		router := NewRouter(config.Config{FreshnessEnabled: enabled, FreshnessRegistries: []string{"docker.io"}}, nil, store, nil, l, nil, &runtimeSDK{}, desiredstate.NewBroadcaster())
		status := 404
		if enabled {
			status = 200
		}
		if rec := freshnessRequest(router, "GET", "/api/image-freshness", ""); rec.Code != status {
			t.Fatal("route registration", enabled, rec.Code)
		}
		instance := freshnessRequest(router, "GET", "/api/instance", "")
		if !strings.Contains(instance.Body.String(), fmt.Sprintf(`"imageFreshness":%t`, enabled)) {
			t.Fatal("capability", enabled, instance.Body)
		}
	}
	// Without immutable image inspection there is nothing safe to compare.
	router := NewRouter(config.Config{FreshnessEnabled: true}, nil, store, nil, l, nil, nil, desiredstate.NewBroadcaster())
	if rec := freshnessRequest(router, "GET", "/api/image-freshness", ""); rec.Code != 404 {
		t.Fatal("freshness offered without identity inspection", rec.Code)
	}
	if strings.Contains(freshnessRequest(router, "GET", "/api/instance", "").Body.String(), `"imageFreshness":true`) {
		t.Fatal("capability advertised without identity inspection")
	}
}
