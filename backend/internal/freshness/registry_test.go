package freshness

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"github.com/lucasreiners/docker-cd/internal/desiredstate"
)

type testKeychain struct {
	auth  authn.Authenticator
	err   error
	block chan struct{}
}

func (k testKeychain) Resolve(authn.Resource) (authn.Authenticator, error) {
	if k.block != nil {
		<-k.block
	}
	if k.err != nil {
		return nil, k.err
	}
	if k.auth == nil {
		return authn.Anonymous, nil
	}
	return k.auth, nil
}
func testImage(t *testing.T, arch, version string) v1.Image {
	t.Helper()
	// Every fixture has a layer so a comparison that downloads one is visible.
	layer, err := random.Layer(1024, types.DockerLayer)
	if err != nil {
		t.Fatal(err)
	}
	base, err := mutate.AppendLayers(empty.Image, layer)
	if err != nil {
		t.Fatal(err)
	}
	config, err := base.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}
	config = config.DeepCopy()
	config.OS, config.Architecture, config.Config.Labels = "linux", arch, map[string]string{"test-version": version}
	img, err := mutate.ConfigFile(base, config)
	if err != nil {
		t.Fatal(err)
	}
	return img
}
func imageIdentity(t *testing.T, ref string, artifact interface{ Digest() (v1.Hash, error) }, arch string) *desiredstate.ImageIdentity {
	t.Helper()
	parsed, err := name.ParseReference(ref)
	if err != nil {
		t.Fatal(err)
	}
	d, err := artifact.Digest()
	if err != nil {
		t.Fatal(err)
	}
	return &desiredstate.ImageIdentity{Status: "available", ImageID: d.String(), Reference: ref, Platform: &desiredstate.ImagePlatform{OS: "linux", Architecture: arch}, PreferredRepositoryDigest: &desiredstate.RepositoryDigest{Repository: parsed.Context().Name(), Digest: d.String(), Kind: "unknown"}, Freshness: "not_checked"}
}
func localRegistry(t *testing.T, h http.Handler) (*httptest.Server, *Registry) {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	authority := strings.TrimPrefix(s.URL, "http://")
	return s, &Registry{Policy: Policy{Allowed: []string{authority}, Private: []string{authority}, Insecure: []string{authority}}, Keychain: testKeychain{}}
}
func publishImage(t *testing.T, ref string, img v1.Image) {
	t.Helper()
	r, err := name.NewTag(ref, name.Insecure)
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.Write(r, img); err != nil {
		t.Fatal(err)
	}
}

func TestCompareMutableTagAndPinnedReference(t *testing.T) {
	var mu sync.Mutex
	var reads []string
	backend := registry.New(registry.Logger(log.New(io.Discard, "", 0)))
	s, c := localRegistry(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		reads = append(reads, r.Method+" "+r.URL.Path)
		mu.Unlock()
		backend.ServeHTTP(w, r)
	}))
	ref := strings.TrimPrefix(s.URL, "http://") + "/app:latest"
	a, b := testImage(t, "amd64", "a"), testImage(t, "amd64", "b")
	publishImage(t, ref, a)
	identity := imageIdentity(t, ref, a, "amd64")
	if got := c.Compare(t.Context(), identity); got.Status != "matches" || got.RunningKind != "manifest" || got.RegistryManifest != got.RunningManifest {
		t.Fatalf("initial: %+v", got)
	}
	publishImage(t, ref, b)
	mu.Lock()
	reads = nil
	mu.Unlock()
	got := c.Compare(t.Context(), identity)
	if got.Status != "differs" || got.RunningManifest == got.RegistryManifest {
		t.Fatalf("tag moved but running identity must remain A: %+v", got)
	}
	configs := map[string]bool{}
	for _, img := range []v1.Image{a, b} {
		config, err := img.ConfigName()
		if err != nil {
			t.Fatal(err)
		}
		configs[config.String()] = true
	}
	mu.Lock()
	if len(reads) == 0 {
		t.Error("comparison read nothing")
	}
	for _, r := range reads {
		if !strings.HasPrefix(r, "GET ") && !strings.HasPrefix(r, "HEAD ") {
			t.Error("comparison mutated registry", r)
		}
		if i := strings.Index(r, "/blobs/"); i >= 0 && !configs[r[i+len("/blobs/"):]] {
			t.Error("comparison downloaded a layer", r)
		}
	}
	mu.Unlock()
	pinned := *identity
	pinned.Reference = identity.PreferredRepositoryDigest.Repository + "@" + identity.PreferredRepositoryDigest.Digest
	if got := c.Compare(t.Context(), &pinned); got.Status != "matches" {
		t.Fatalf("pinned immutable target: %+v", got)
	}
	missing := *identity
	missing.Status = "unavailable"
	missing.PreferredRepositoryDigest = nil
	mu.Lock()
	before := len(reads)
	mu.Unlock()
	if got := c.Compare(t.Context(), &missing); got.Status != "unknown" {
		t.Fatal(got)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(reads) != before {
		t.Fatal("queried registry without comparable running metadata")
	}
}

func TestIndexComparisonUsesOnlyRunningPlatform(t *testing.T) {
	s, c := localRegistry(t, registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	ref := strings.TrimPrefix(s.URL, "http://") + "/multi:latest"
	tag, _ := name.NewTag(ref, name.Insecure)
	amd, armA, armB := testImage(t, "amd64", "stable"), testImage(t, "arm64", "a"), testImage(t, "arm64", "b")
	index := func(arm v1.Image) v1.ImageIndex {
		return mutate.AppendManifests(empty.Index, mutate.IndexAddendum{Add: amd, Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "linux", Architecture: "amd64"}}}, mutate.IndexAddendum{Add: arm, Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "linux", Architecture: "arm64"}}})
	}
	a, b := index(armA), index(armB)
	if err := remote.WriteIndex(tag, a); err != nil {
		t.Fatal(err)
	}
	identity := imageIdentity(t, ref, a, "amd64")
	if err := remote.WriteIndex(tag, b); err != nil {
		t.Fatal(err)
	}
	got := c.Compare(t.Context(), identity)
	if got.Status != "matches" || got.RegistryDigest == got.RunningDigest || got.RegistryManifest != got.RunningManifest || got.RegistryKind != "index" {
		t.Fatalf("other architecture must not mark running amd64 outdated: %+v", got)
	}
	// Running repository identity can be a platform manifest while the tag is an index.
	manifestIdentity := imageIdentity(t, ref, amd, "amd64")
	if got := c.Compare(t.Context(), manifestIdentity); got.Status != "matches" || got.RunningKind != "manifest" || got.RegistryKind != "index" {
		t.Fatal(got)
	}
	wrong := imageIdentity(t, ref, amd, "s390x")
	if got := c.Compare(t.Context(), wrong); got.Status != "unknown" || got.Reason != "platform_unavailable" {
		t.Fatal(got)
	}
	// The running platform's own manifest changing is the difference to report.
	armIdentity := imageIdentity(t, ref, a, "arm64")
	if got := c.Compare(t.Context(), armIdentity); got.Status != "differs" || got.RunningManifest == got.RegistryManifest || got.RunningKind != "index" || got.Platform == nil || got.Platform.Architecture != "arm64" {
		t.Fatalf("running platform changed within the index: %+v", got)
	}
	// An index entry whose image is built for another platform proves nothing.
	mislabelled := mutate.AppendManifests(empty.Index, mutate.IndexAddendum{Add: armB, Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "linux", Architecture: "amd64"}}})
	if err := remote.WriteIndex(tag, mislabelled); err != nil {
		t.Fatal(err)
	}
	if got := c.Compare(t.Context(), identity); got.Status != "unknown" || got.Reason != "platform_unavailable" {
		t.Fatalf("mislabelled platform compared: %+v", got)
	}
	duplicate := mutate.AppendManifests(empty.Index, mutate.IndexAddendum{Add: amd, Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "linux", Architecture: "amd64"}}}, mutate.IndexAddendum{Add: testImage(t, "amd64", "other"), Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "linux", Architecture: "amd64"}}})
	if err := remote.WriteIndex(tag, duplicate); err != nil {
		t.Fatal(err)
	}
	if got := c.Compare(t.Context(), identity); got.Status != "unknown" {
		t.Fatal("ambiguous platform", got)
	}
}

func TestRegistryPolicyAuthAndRateLimits(t *testing.T) {
	backend := registry.New(registry.Logger(log.New(io.Discard, "", 0)))
	var requireAuth atomic.Bool
	s, c := localRegistry(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, ok := r.BasicAuth()
		if requireAuth.Load() && (!ok || u != "fixture" || p != "dummy-password") {
			w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
			w.WriteHeader(401)
			return
		}
		backend.ServeHTTP(w, r)
	}))
	ref := strings.TrimPrefix(s.URL, "http://") + "/private:latest"
	a := testImage(t, "amd64", "a")
	publishImage(t, ref, a)
	identity := imageIdentity(t, ref, a, "amd64")
	requireAuth.Store(true)
	if got := c.Compare(t.Context(), identity); got.Status != "failed" || got.Reason != "registry_authentication_failed" {
		t.Fatal(got)
	}
	c.Keychain = testKeychain{auth: authn.FromConfig(authn.AuthConfig{Username: "fixture", Password: "dummy-password"})}
	if got := c.Compare(t.Context(), identity); got.Status != "matches" {
		t.Fatal(got)
	}
	c.Keychain = testKeychain{err: errors.New("SECRET helper output")}
	got := c.Compare(t.Context(), identity)
	encoded, _ := json.Marshal(got)
	if got.Reason != "credentials_unavailable" || strings.Contains(string(encoded), "SECRET") {
		t.Fatal(string(encoded))
	}
	c.Keychain = testKeychain{}
	c.Policy.Private = nil
	if got := c.Compare(t.Context(), identity); got.Reason != "registry_access_blocked" {
		t.Fatal("private address not denied", got)
	}
	c.Policy.Allowed = nil
	if got := c.Compare(t.Context(), identity); got.Reason != "registry_not_allowed" {
		t.Fatal(got)
	}
	var requests atomic.Int32
	rate, limited := localRegistry(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Retry-After", "120")
		w.WriteHeader(429)
	}))
	rid := imageIdentity(t, strings.TrimPrefix(rate.URL, "http://")+"/app:latest", a, "amd64")
	got = limited.Compare(t.Context(), rid)
	if got.Reason != "registry_rate_limited" || got.RetryAt == nil || time.Until(*got.RetryAt) < time.Minute {
		t.Fatal(got)
	}
	before := requests.Load()
	limited.Compare(t.Context(), rid)
	if requests.Load() != before {
		t.Fatal("ignored rate-limit backoff")
	}
	for header, want := range map[string][2]time.Duration{
		time.Now().Add(10 * time.Minute).UTC().Format(http.TimeFormat): {9 * time.Minute, 11 * time.Minute},
		"999999": {59 * time.Minute, 61 * time.Minute},
		"soon":   {30 * time.Second, 61 * time.Second},
		"":       {30 * time.Second, 61 * time.Second},
		"-5":     {30 * time.Second, 61 * time.Second},
	} {
		dated, registry := localRegistry(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if header != "" {
				w.Header().Set("Retry-After", header)
			}
			w.Header().Set("X-Secret", "token-secret")
			w.WriteHeader(429)
			_, _ = w.Write([]byte(`{"errors":[{"code":"TOOMANYREQUESTS","message":"token-secret"}]}`))
		}))
		got := registry.Compare(t.Context(), imageIdentity(t, strings.TrimPrefix(dated.URL, "http://")+"/app:latest", a, "amd64"))
		encoded, _ := json.Marshal(got)
		if got.Status != "failed" || got.Reason != "registry_rate_limited" || got.RetryAt == nil || strings.Contains(string(encoded), "token-secret") {
			t.Fatalf("Retry-After %q: %s", header, encoded)
		}
		if wait := time.Until(*got.RetryAt); wait < want[0] || wait > want[1] {
			t.Fatalf("Retry-After %q waits %s", header, wait)
		}
	}
}

func TestRegistryRejectsForeignAuthRealmAndRedirect(t *testing.T) {
	for _, mode := range []string{"auth", "redirect"} {
		t.Run(mode, func(t *testing.T) {
			var reached atomic.Bool
			trap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached.Store(true); w.WriteHeader(200) }))
			defer trap.Close()
			s, c := localRegistry(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if mode == "auth" {
					w.Header().Set("WWW-Authenticate", `Bearer realm="`+trap.URL+`/token",service="trap"`)
					w.WriteHeader(401)
				} else {
					http.Redirect(w, r, trap.URL+"/metadata", http.StatusTemporaryRedirect)
				}
			}))
			identity := imageIdentity(t, strings.TrimPrefix(s.URL, "http://")+"/app:latest", testImage(t, "amd64", "x"), "amd64")
			c.Keychain = testKeychain{auth: authn.FromConfig(authn.AuthConfig{Username: "fixture", Password: "secret-not-real"})}
			got := c.Compare(t.Context(), identity)
			if reached.Load() || (got.Status != "unknown" && got.Status != "failed") {
				t.Fatalf("foreign destination reached=%v result=%+v", reached.Load(), got)
			}
		})
	}
}

func TestRegistryCancellationAndMetadataBounds(t *testing.T) {
	s, c := localRegistry(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	identity := imageIdentity(t, strings.TrimPrefix(s.URL, "http://")+"/app:latest", testImage(t, "amd64", "x"), "amd64")
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if got := c.Compare(ctx, identity); got.Status != "failed" || got.Reason != "check_timed_out" {
		t.Fatal(got)
	}
	big, limited := localRegistry(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/" {
			w.WriteHeader(200)
			return
		}
		w.Header().Set("Content-Length", "5000000")
		w.WriteHeader(200)
	}))
	identity.Reference = strings.TrimPrefix(big.URL, "http://") + "/app:latest"
	identity.PreferredRepositoryDigest.Repository = strings.TrimPrefix(big.URL, "http://") + "/app"
	if got := limited.Compare(t.Context(), identity); got.Reason != "metadata_limit_exceeded" {
		t.Fatal(got)
	}
}

func TestPublicAddressPolicyRejectsSpecialPurposeRanges(t *testing.T) {
	for _, address := range []string{
		"127.0.0.1", "10.1.2.3", "172.20.0.1", "192.168.1.1", "169.254.169.254", "100.64.0.1", "100.127.255.254",
		"198.18.0.1", "198.19.255.254", "192.0.0.8", "192.0.2.1", "203.0.113.5", "0.0.0.0", "224.0.0.1", "255.255.255.255",
		"::", "::1", "::ffff:10.0.0.1", "::ffff:127.0.0.1", "::ffff:100.64.0.1", "64:ff9b::a00:1", "64:ff9b:1::1",
		"fc00::1", "fd12:3456::1", "fe80::1", "ff02::1", "2001:db8::1", "2002:a00:1::1", "2001::1",
	} {
		if publicIP(net.ParseIP(address)) {
			t.Errorf("%s accepted as a public destination", address)
		}
	}
	for _, address := range []string{"1.1.1.1", "140.82.112.3", "::ffff:8.8.8.8", "2606:4700:4700::1111", "2a00:1450:4001::1"} {
		if !publicIP(net.ParseIP(address)) {
			t.Errorf("%s rejected", address)
		}
	}
	if publicIP(nil) {
		t.Error("missing address accepted")
	}
}

func TestCompareRequiresRegistryIdentityToBeTheRunningImage(t *testing.T) {
	s, c := localRegistry(t, registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	ref := strings.TrimPrefix(s.URL, "http://") + "/app:latest"
	a, b := testImage(t, "amd64", "a"), testImage(t, "amd64", "b")
	publishImage(t, ref, a)
	identity := imageIdentity(t, ref, a, "amd64")
	publishImage(t, ref, b)
	// The classic image store identifies an image by its config digest.
	config, err := a.ConfigName()
	if err != nil {
		t.Fatal(err)
	}
	identity.ImageID = config.String()
	if got := c.Compare(t.Context(), identity); got.Status != "differs" {
		t.Fatalf("config-digest image ID: %+v", got)
	}
	// A repository digest that describes some other image proves nothing.
	for _, other := range []string{"sha256:" + strings.Repeat("a", 64), func() string { d, _ := b.Digest(); return d.String() }()} {
		identity.ImageID = other
		if got := c.Compare(t.Context(), identity); got.Status != "unknown" || got.Reason != "incomparable_identity" || got.RegistryDigest != "" {
			t.Fatalf("unrelated image ID %s: %+v", other, got)
		}
	}
}

func TestCompareDoesNotWaitForAHungCredentialHelper(t *testing.T) {
	var requests atomic.Int32
	s, c := localRegistry(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests.Add(1) }))
	block := make(chan struct{})
	defer close(block)
	c.Keychain = testKeychain{block: block}
	identity := imageIdentity(t, strings.TrimPrefix(s.URL, "http://")+"/app:latest", testImage(t, "amd64", "a"), "amd64")
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	started := time.Now()
	got := c.Compare(ctx, identity)
	if got.Status != "failed" || got.Reason != "check_timed_out" || time.Since(started) > 5*time.Second || requests.Load() != 0 {
		t.Fatalf("hung helper: %+v after %s", got, time.Since(started))
	}
}
