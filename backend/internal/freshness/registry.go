// Package freshness compares registry metadata without pulling layers or mutating Docker.
package freshness

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/containerd/platforms"
	"github.com/distribution/reference"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"github.com/lucasreiners/docker-cd/internal/desiredstate"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

const metadataLimit = 4 * 1024 * 1024

var (
	errPolicy   = errors.New("registry access blocked by policy")
	errMetadata = errors.New("registry metadata limit exceeded")
	errPlatform = errors.New("platform metadata unavailable or ambiguous")
	errMedia    = errors.New("unsupported image manifest")
)

type Policy struct {
	Allowed  []string
	Private  []string
	Insecure []string
}

func host(raw string) string {
	raw = strings.ToLower(strings.TrimSpace(raw))
	if raw == "docker.io" || raw == "index.docker.io" {
		return "registry-1.docker.io"
	}
	return raw
}
func contains(values []string, value string) bool {
	for _, v := range values {
		if host(v) == host(value) {
			return true
		}
	}
	return false
}

func (p Policy) Validate() error {
	if len(p.Allowed) > 64 || len(p.Private) > 64 || len(p.Insecure) > 64 {
		return errPolicy
	}
	for _, values := range [][]string{p.Allowed, p.Private, p.Insecure} {
		for _, value := range values {
			if len(value) > 255 || strings.ContainsAny(value, "/@?#\\ \t\n") || value == "" {
				return errPolicy
			}
			if _, err := name.NewRegistry(value); err != nil {
				return errPolicy
			}
		}
	}
	for _, values := range [][]string{p.Private, p.Insecure} {
		for _, value := range values {
			if !contains(p.Allowed, value) {
				return errPolicy
			}
		}
	}
	return nil
}

type Comparison struct {
	Status           string                      `json:"status"`
	Reason           string                      `json:"reason,omitempty"`
	Repository       string                      `json:"repository,omitempty"`
	RunningDigest    string                      `json:"runningDigest,omitempty"`
	RegistryDigest   string                      `json:"registryDigest,omitempty"`
	RunningKind      string                      `json:"runningKind,omitempty"`
	RegistryKind     string                      `json:"registryKind,omitempty"`
	RunningManifest  string                      `json:"runningManifest,omitempty"`
	RegistryManifest string                      `json:"registryManifest,omitempty"`
	Platform         *desiredstate.ImagePlatform `json:"platform,omitempty"`
	RetryAt          *time.Time                  `json:"retryAt,omitempty"`
}

type Registry struct {
	Policy   Policy
	Keychain authn.Keychain
	// Transport is injectable for isolated tests. Production uses the policy's
	// DNS/IP-checking dialer and never exposes this option through HTTP.
	Transport http.RoundTripper
	mu        sync.Mutex
	backoff   map[string]time.Time
}

func (r *Registry) Compare(ctx context.Context, identity *desiredstate.ImageIdentity) Comparison {
	unknown := func(reason string) Comparison { return Comparison{Status: "unknown", Reason: reason} }
	if identity == nil || identity.Status != "available" || identity.PreferredRepositoryDigest == nil || identity.Platform == nil || identity.ImageID == "" {
		return unknown("running_identity_unavailable")
	}
	if len(identity.Reference) > 4096 {
		return unknown("unsupported_reference")
	}
	normal, err := reference.ParseNormalizedNamed(identity.Reference)
	if err != nil {
		return unknown("unsupported_reference")
	}
	digest := identity.PreferredRepositoryDigest
	if digest.Repository != normal.Name() || len(digest.Digest) > 128 {
		return unknown("incomparable_identity")
	}
	registryHost := host(reference.Domain(normal))
	if r.Policy.Validate() != nil || !contains(r.Policy.Allowed, registryHost) {
		return unknown("registry_not_allowed")
	}
	r.mu.Lock()
	retryAt := r.backoff[registryHost]
	r.mu.Unlock()
	if time.Now().Before(retryAt) {
		return Comparison{Status: "failed", Reason: "registry_rate_limited", RetryAt: &retryAt}
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	options := []name.Option{}
	if contains(r.Policy.Insecure, registryHost) {
		options = append(options, name.Insecure)
	}
	ref, err := name.ParseReference(normal.String(), options...)
	if err != nil {
		return unknown("unsupported_reference")
	}
	old, err := name.NewDigest(normal.Name()+"@"+digest.Digest, options...)
	if err != nil {
		return unknown("incomparable_identity")
	}
	p := normalizedPlatform(identity.Platform.OS, identity.Platform.Architecture, identity.Platform.Variant)
	if p.OS == "" || p.Architecture == "" {
		return unknown("platform_unavailable")
	}
	base := r.Transport
	if base == nil {
		tr := r.policyTransport()
		base = tr
		defer tr.CloseIdleConnections()
	}
	guard := &metadataTransport{base: base, registry: registryHost, policy: r.Policy}
	keys := r.Keychain
	if keys == nil {
		keys = authn.DefaultKeychain
	}
	// The default keychain ignores its context while a credential helper runs,
	// so a helper that never exits must not hold the worker past the deadline.
	type resolved struct {
		auth authn.Authenticator
		err  error
	}
	credentials := make(chan resolved, 1)
	go func() {
		auth, err := authn.Resolve(ctx, keys, ref.Context().Registry)
		credentials <- resolved{auth, err}
	}()
	var auth authn.Authenticator
	select {
	case got := <-credentials:
		if got.err != nil {
			return Comparison{Status: "failed", Reason: "credentials_unavailable"}
		}
		auth = got.auth
	case <-ctx.Done():
		return r.failure(registryHost, ctx.Err(), guard)
	}
	opts := []remote.Option{remote.WithContext(ctx), remote.WithTransport(guard), remote.WithAuth(auth), remote.WithRetryPredicate(func(error) bool { return false }), remote.WithUserAgent("docker-cd-freshness")}
	current, err := remote.Get(ref, opts...)
	if err != nil {
		return r.failure(registryHost, err, guard)
	}
	currentManifest, err := resolveManifest(current, p, 0)
	if err != nil {
		return r.failure(registryHost, err, guard)
	}
	running := current
	if current.Digest.String() != digest.Digest {
		running, err = remote.Get(old, opts...)
		if err != nil {
			var remoteErr *transport.Error
			if errors.As(err, &remoteErr) && remoteErr.StatusCode == http.StatusNotFound {
				return unknown("running_manifest_unavailable")
			}
			return r.failure(registryHost, err, guard)
		}
	}
	runningManifest, err := resolveManifest(running, p, 0)
	if err != nil {
		return r.failure(registryHost, err, guard)
	}
	// The daemon reports the running image either by its config digest or, with
	// the containerd image store, by its manifest or index digest. A repository
	// digest that resolves to none of these is not evidence about this container.
	if id := identity.ImageID; id != runningManifest.config && id != runningManifest.digest && id != running.Digest.String() {
		return unknown("incomparable_identity")
	}
	status := "matches"
	if currentManifest.digest != runningManifest.digest {
		status = "differs"
	}
	return Comparison{Status: status, Repository: normal.Name(), RunningDigest: digest.Digest, RegistryDigest: current.Digest.String(), RunningKind: kind(running.MediaType), RegistryKind: kind(current.MediaType), RunningManifest: runningManifest.digest, RegistryManifest: currentManifest.digest, Platform: &desiredstate.ImagePlatform{OS: p.OS, Architecture: p.Architecture, Variant: p.Variant}}
}

func normalizedPlatform(os, arch, variant string) v1.Platform {
	p := platforms.Normalize(ocispec.Platform{OS: os, Architecture: arch, Variant: variant})
	return v1.Platform{OS: p.OS, Architecture: p.Architecture, Variant: p.Variant}
}

// Resolve both sides to a unique platform manifest. Index digests are never
// compared directly with manifest/config digests. ConfigFile fetches metadata
// only; no Layer/Compressed/Uncompressed API is used anywhere in this package.
type platformManifest struct{ digest, config string }

func resolveManifest(d *remote.Descriptor, p v1.Platform, depth int) (platformManifest, error) {
	if depth > 2 {
		return platformManifest{}, errMedia
	}
	if kind(d.MediaType) == "index" {
		index, err := d.ImageIndex()
		if err != nil {
			return platformManifest{}, err
		}
		manifest, err := index.IndexManifest()
		if err != nil {
			return platformManifest{}, err
		}
		if len(manifest.Manifests) > 128 {
			return platformManifest{}, errMetadata
		}
		var candidates []v1.Descriptor
		for _, candidate := range manifest.Manifests {
			if candidate.Platform == nil {
				continue
			}
			cp := normalizedPlatform(candidate.Platform.OS, candidate.Platform.Architecture, candidate.Platform.Variant)
			if cp.OS == p.OS && cp.Architecture == p.Architecture && cp.Variant == p.Variant && candidate.Platform.OSVersion == "" && len(candidate.Platform.OSFeatures) == 0 {
				candidates = append(candidates, candidate)
			}
		}
		if len(candidates) != 1 {
			return platformManifest{}, errPlatform
		}
		candidate := candidates[0]
		// A nested index cannot establish a unique runnable platform by itself.
		if kind(candidate.MediaType) != "manifest" {
			return platformManifest{}, errMedia
		}
		img, err := index.Image(candidate.Digest)
		if err != nil {
			return platformManifest{}, err
		}
		return checkedImage(img, p)
	}
	if kind(d.MediaType) != "manifest" {
		return platformManifest{}, errMedia
	}
	img, err := d.Image()
	if err != nil {
		return platformManifest{}, err
	}
	return checkedImage(img, p)
}
func checkedImage(img v1.Image, p v1.Platform) (platformManifest, error) {
	config, err := img.ConfigFile()
	if err != nil {
		return platformManifest{}, err
	}
	cp := normalizedPlatform(config.OS, config.Architecture, config.Variant)
	if cp.OS != p.OS || cp.Architecture != p.Architecture || cp.Variant != p.Variant || config.OSVersion != "" || len(config.OSFeatures) > 0 {
		return platformManifest{}, errPlatform
	}
	d, err := img.Digest()
	if err != nil {
		return platformManifest{}, err
	}
	c, err := img.ConfigName()
	return platformManifest{digest: d.String(), config: c.String()}, err
}
func kind(t types.MediaType) string {
	switch t {
	case types.OCIImageIndex, types.DockerManifestList:
		return "index"
	case types.OCIManifestSchema1, types.DockerManifestSchema2:
		return "manifest"
	default:
		return "unknown"
	}
}

func (r *Registry) failure(registry string, err error, requests *metadataTransport) Comparison {
	result := Comparison{Status: "failed", Reason: "registry_unavailable"}
	switch {
	case errors.Is(err, errPolicy):
		result.Status, result.Reason = "unknown", "registry_access_blocked"
	case errors.Is(err, errPlatform):
		result.Status, result.Reason = "unknown", "platform_unavailable"
	case errors.Is(err, errMedia), errors.Is(err, remote.ErrSchema1):
		result.Status, result.Reason = "unknown", "unsupported_manifest"
	case errors.Is(err, errMetadata):
		result.Status, result.Reason = "unknown", "metadata_limit_exceeded"
	case errors.Is(err, context.DeadlineExceeded):
		result.Reason = "check_timed_out"
	case errors.Is(err, context.Canceled):
		result.Reason = "check_cancelled"
	}
	var e *transport.Error
	if errors.As(err, &e) {
		switch e.StatusCode {
		case 401, 403:
			result.Reason = "registry_authentication_failed"
		case 404:
			result.Reason = "registry_reference_not_found"
		case 429:
			result.Reason = "registry_rate_limited"
		}
	}
	if requests.rateLimitUntil.After(time.Now()) {
		result.Status, result.Reason = "failed", "registry_rate_limited"
		result.RetryAt = &requests.rateLimitUntil
		r.mu.Lock()
		if r.backoff == nil {
			r.backoff = make(map[string]time.Time)
		}
		r.backoff[registry] = requests.rateLimitUntil
		r.mu.Unlock()
	}
	return result // Never return/log the credential-bearing underlying error.
}

func (r *Registry) policyTransport() *http.Transport {
	dialer := &net.Dialer{Timeout: 3 * time.Second}
	return &http.Transport{MaxIdleConns: 8, MaxIdleConnsPerHost: 4, IdleConnTimeout: 30 * time.Second, ResponseHeaderTimeout: 5 * time.Second, TLSHandshakeTimeout: 5 * time.Second,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			h, port, err := net.SplitHostPort(address)
			if err != nil {
				return nil, errPolicy
			}
			ips, err := net.DefaultResolver.LookupIPAddr(ctx, h)
			if err != nil {
				return nil, err
			}
			for _, ip := range ips {
				publicOnly, _ := ctx.Value(publicOnlyKey{}).(bool)
				if (publicOnly || (!contains(r.Policy.Private, address) && !contains(r.Policy.Private, h))) && !publicIP(ip.IP) {
					return nil, errPolicy
				}
			}
			for _, ip := range ips {
				conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.IP.String(), port))
				if err == nil {
					return conn, nil
				}
			}
			return nil, errors.New("registry connection failed")
		},
	}
}

type metadataTransport struct {
	base           http.RoundTripper
	registry       string
	policy         Policy
	requests       int
	rateLimitUntil time.Time
	redirects      map[string]bool
}

func (t *metadataTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	t.requests++
	h := host(req.URL.Host)
	redirect := t.redirects[req.URL.String()]
	allowed := h == t.registry || (t.registry == "registry-1.docker.io" && h == "auth.docker.io") || redirect
	if !allowed || req.URL.User != nil || req.URL.Fragment != "" || (req.URL.Scheme != "https" && !(req.URL.Scheme == "http" && contains(t.policy.Insecure, h))) || t.requests > 32 {
		return nil, errPolicy
	}
	if req.Method != http.MethodGet && req.Method != http.MethodHead && !(req.Method == http.MethodPost && !strings.HasPrefix(req.URL.Path, "/v2/")) {
		return nil, errPolicy
	}
	if redirect {
		// Blob metadata is commonly served by a registry CDN. Only exact URLs
		// learned from config-blob redirects are admitted; auth challenges cannot
		// grant destinations. Never forward registry credentials/cookies there.
		if req.Method != http.MethodGet || !publicRedirect(req.Context(), req.URL) {
			return nil, errPolicy
		}
		req = req.Clone(context.WithValue(req.Context(), publicOnlyKey{}, true))
		req.Header = req.Header.Clone()
		req.Header.Del("Authorization")
		req.Header.Del("Proxy-Authorization")
		req.Header.Del("Cookie")
	}
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 && req.Method == http.MethodGet && (redirect || (h == t.registry && strings.Contains(req.URL.Path, "/blobs/"))) {
		destination, e := req.URL.Parse(resp.Header.Get("Location"))
		if e != nil || destination.User != nil || destination.Fragment != "" || destination.Scheme != "https" || (destination.Port() != "" && destination.Port() != "443") || len(t.redirects) >= 4 {
			resp.Body.Close()
			return nil, errPolicy
		}
		if t.redirects == nil {
			t.redirects = make(map[string]bool)
		}
		t.redirects[destination.String()] = true
	}
	if resp.StatusCode == 429 {
		delay := time.Minute
		if secs, e := strconv.Atoi(resp.Header.Get("Retry-After")); e == nil && secs > 0 {
			delay = time.Duration(min(secs, 3600)) * time.Second
		} else if at, e := http.ParseTime(resp.Header.Get("Retry-After")); e == nil && at.After(time.Now()) {
			delay = min(time.Until(at), time.Hour)
		}
		t.rateLimitUntil = time.Now().Add(delay)
	}
	if resp.ContentLength > metadataLimit {
		resp.Body.Close()
		return nil, errMetadata
	}
	resp.Body = &boundedBody{ReadCloser: resp.Body, remaining: metadataLimit}
	return resp, nil
}

type publicOnlyKey struct{}

func publicRedirect(ctx context.Context, u *url.URL) bool {
	if u.Scheme != "https" || u.User != nil || (u.Port() != "" && u.Port() != "443") {
		return false
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, u.Hostname())
	if err != nil || len(ips) == 0 {
		return false
	}
	for _, ip := range ips {
		if !publicIP(ip.IP) {
			return false
		}
	}
	return true
}

// Special-purpose ranges that are routable inside a network but are not public
// internet destinations (IANA special-purpose registries, plus NAT64 which can
// embed any IPv4 address).
var nonPublic = func() []netip.Prefix {
	var out []netip.Prefix
	for _, p := range []string{
		"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12",
		"192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "192.168.0.0/16", "198.18.0.0/15",
		"198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/3",
		"::/127", "64:ff9b::/96", "64:ff9b:1::/48", "100::/64", "2001::/23", "2001:db8::/32",
		"2002::/16", "3fff::/20", "5f00::/16", "fc00::/7", "fe80::/10", "ff00::/8",
	} {
		out = append(out, netip.MustParsePrefix(p))
	}
	return out
}()

// publicIP is the single address policy for registries without a private
// opt-in and for every redirect target. IPv4-mapped addresses are judged as IPv4.
func publicIP(ip net.IP) bool {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return false
	}
	addr = addr.Unmap()
	if !addr.IsGlobalUnicast() {
		return false
	}
	for _, p := range nonPublic {
		if p.Contains(addr) {
			return false
		}
	}
	return true
}

type boundedBody struct {
	io.ReadCloser
	remaining int
}

func (b *boundedBody) Read(p []byte) (int, error) {
	if b.remaining == 0 {
		var probe [1]byte
		n, err := b.ReadCloser.Read(probe[:])
		if n > 0 {
			return 0, errMetadata
		}
		return 0, err
	}
	if len(p) > b.remaining {
		p = p[:b.remaining]
	}
	n, err := b.ReadCloser.Read(p)
	b.remaining -= n
	return n, err
}
