//go:build integration

package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lucasreiners/docker-cd/internal/desiredstate"
	"github.com/lucasreiners/docker-cd/internal/freshness"
	"github.com/lucasreiners/docker-cd/tests/integration/dind"
	"github.com/lucasreiners/docker-cd/tests/integration/harness"
)

func readFreshness(t *testing.T, router http.Handler) freshness.Snapshot {
	t.Helper()
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/image-freshness", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("freshness status %d: %s", w.Code, w.Body.String())
	}
	var snapshot freshness.Snapshot
	if err := json.Unmarshal(w.Body.Bytes(), &snapshot); err != nil {
		t.Fatal(err)
	}
	return snapshot
}

// checkFreshness starts checks until the stack's single container reports the
// wanted status. A recheck within the service's short dedup window is a no-op,
// so a moved tag is only visible to a later request.
func checkFreshness(t *testing.T, router http.Handler, scope, stack, want string) freshness.Record {
	t.Helper()
	deadline := time.Now().Add(45 * time.Second)
	for {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/image-freshness/check", strings.NewReader(`{"stack":"`+scope+`"}`)))
		if w.Code != http.StatusAccepted && w.Code != http.StatusConflict {
			t.Fatalf("check status %d: %s", w.Code, w.Body.String())
		}
		var last freshness.Record
		finished := false
		for range 150 {
			snapshot := readFreshness(t, router)
			if !snapshot.Checking {
				for _, r := range snapshot.Results {
					if r.Stack == stack {
						last = r
					}
				}
				finished = true
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		if !finished {
			t.Fatal("check did not finish")
		}
		if last.Result.Status == want {
			return last
		}
		if time.Now().After(deadline) {
			t.Fatalf("stack %s never reported %s: %+v", stack, want, last)
		}
		time.Sleep(time.Second)
	}
}

// The registry tag moves from A to B while the container keeps running A. The
// check must report the difference from registry metadata alone: the daemon's
// local tag, the container and an in-flight deployment all stay untouched.
func TestFreshnessDetectsMovedTagWithoutChangingRuntime(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	h, err := harness.New(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	fixture, err := dind.NewMutableImage(ctx, h.Env)
	if err != nil {
		t.Fatal(err)
	}
	compose := strings.ReplaceAll(harness.Compose("freshness-a"), harness.Image, fixture.Ref)
	if _, err := h.Commit(map[string]*string{"apps/web/compose.yaml": &compose}, "use mutable image"); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(h.Router)
	defer server.Close()
	h.Start()
	waitSynced(t, h, 2)
	api, err := dind.NewSDKClient(h.Env.DockerHost)
	if err != nil {
		t.Fatal(err)
	}
	defer api.Close()
	c1 := waitForMutableImageContainer(t, ctx, api, "apps/web", fixture.Initial.ImageID, "")

	w := httptest.NewRecorder()
	h.Router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/instance", nil))
	if !strings.Contains(w.Body.String(), `"imageFreshness":true`) {
		t.Fatalf("capability not advertised: %s", w.Body.String())
	}
	if got := readFreshness(t, h.Router); got.Checking || len(got.Results) != 2 || got.Results[0].Result.Status != "not_checked" {
		t.Fatalf("freshness before any check: %+v", got)
	}

	same := checkFreshness(t, h.Router, "apps/web", "apps/web", "matches")
	if same.ImageID != fixture.Initial.ImageID || same.Result.RunningDigest != fixture.Initial.Digest || same.Result.RegistryDigest != fixture.Initial.Digest || same.Result.Stale {
		t.Fatalf("unchanged tag: %+v", same)
	}
	for _, r := range readFreshness(t, h.Router).Results {
		if r.Stack == "infra/cache" && r.Result.Status != "not_checked" {
			t.Fatalf("stack-scoped check touched another stack: %+v", r)
		}
	}

	changed, err := fixture.PublishChanged(ctx)
	if err != nil {
		t.Fatal(err)
	}
	work := observeWork(t, ctx, server.URL)
	defer work.Close()
	operationsBefore := len(work.operations())

	// Hold a real deployment of the other stack in Compose while checking.
	h.Gate.Arm()
	defer h.Gate.Release()
	cache := harness.Compose("cache-v2")
	revision, err := h.Commit(map[string]*string{"infra/cache/compose.yaml": &cache}, "update cache during check")
	if err != nil {
		t.Fatal(err)
	}
	postWebhook(t, server.URL, revision, true, http.StatusOK)
	eventually(t, "cache deployment reaches Compose", h.Gate.Waiting)
	operationsDeploying := len(work.operations())

	moved := checkFreshness(t, h.Router, "", "apps/web", "differs")
	if moved.Result.RunningDigest != fixture.Initial.Digest || moved.Result.RegistryDigest != changed.Digest || moved.Result.RunningManifest == moved.Result.RegistryManifest || moved.Result.Stale {
		t.Fatalf("moved tag: %+v", moved)
	}
	if moved.ImageID != fixture.Initial.ImageID || !strings.HasPrefix(c1.ID, moved.ContainerID) {
		t.Fatalf("difference attributed to another container or image: %+v", moved)
	}
	// Docker Hub is outside this instance's allowlist, so the instance-wide
	// check must decline the other stack's image rather than contact it.
	for _, r := range readFreshness(t, h.Router).Results {
		if r.Stack == "infra/cache" && (r.Result.Status != "unknown" || r.Result.Reason != "registry_not_allowed") {
			t.Fatalf("image outside the registry allowlist was checked: %+v", r)
		}
	}

	if !h.Gate.Waiting() {
		t.Fatal("check released or cancelled the in-flight deployment")
	}
	if got := len(work.operations()); got != operationsDeploying || got <= operationsBefore {
		t.Fatalf("check changed operations: before=%d deploying=%d now=%d", operationsBefore, operationsDeploying, got)
	}
	if local, err := fixture.LocalImageID(ctx); err != nil || local != fixture.Initial.ImageID {
		t.Fatalf("check moved the local tag: %s, %v", local, err)
	}
	if remote, err := fixture.RemoteDigest(ctx); err != nil || remote != changed.Digest {
		t.Fatalf("check changed the registry: %s, %v", remote, err)
	}
	current, err := api.ContainerInspect(ctx, c1.ID)
	if err != nil || !current.State.Running || current.Image != fixture.Initial.ImageID || current.State.StartedAt != c1.State.StartedAt {
		t.Fatalf("check disturbed the running container: %+v, %v", current.State, err)
	}
	for _, s := range h.Store.GetStacks() {
		if s.Path == "apps/web" && s.Status != desiredstate.StackSyncSynced {
			t.Fatalf("check changed deployment state: %+v", s)
		}
	}

	h.Gate.Release()
	waitSynced(t, h, 2)
	if current := waitForMutableImageContainer(t, ctx, api, "apps/web", fixture.Initial.ImageID, ""); current.ID != c1.ID {
		t.Fatal("the differing image was deployed without an update request")
	}
	if still := checkFreshness(t, h.Router, "apps/web", "apps/web", "differs"); still.Result.RegistryDigest != changed.Digest {
		t.Fatalf("difference lost after unrelated deployment: %+v", still)
	}
}
