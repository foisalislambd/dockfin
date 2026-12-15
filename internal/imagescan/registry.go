package imagescan

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/dockfin/dockfin/internal/netsafe"
	"github.com/dockfin/dockfin/internal/notify"
)

// dockerHubBase is replaced in tests.
var dockerHubBase = "https://hub.docker.com"

// ListTags reads public tags for a repository. Docker Hub uses its JSON API.
// Other registries use the OCI tags list, with an anonymous bearer token when the registry asks for one.
func ListTags(ctx context.Context, client *http.Client, imageRef string) ([]string, error) {
	repo, _, ok := ImageName(imageRef)
	if !ok {
		return nil, fmt.Errorf("image reference is not a registry image")
	}
	if client == nil {
		// Default to the SSRF-safe client: a registry host is user input.
		client = notify.Client(notify.URLPolicy{})
	}
	if strings.HasPrefix(repo, "docker.io/") {
		return ociTags(ctx, client, "registry-1.docker.io", strings.TrimPrefix(repo, "docker.io/"))
	}
	host, path, _ := strings.Cut(repo, "/")
	return ociTags(ctx, client, host, path)
}

// registryHostForTest replaces the registry origin in tests.
var registryHostForTest string

func registryRoot(host string) string {
	if registryHostForTest != "" {
		return strings.TrimRight(registryHostForTest, "/")
	}
	return "https://" + host
}

func ociTags(ctx context.Context, client *http.Client, host, repo string) ([]string, error) {
	endpoint := registryRoot(host) + "/v2/" + escapeRepoPath(repo) + "/tags/list"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode == http.StatusUnauthorized {
		challenge := res.Header.Get("Www-Authenticate")
		res.Body.Close()
		token, err := anonymousToken(ctx, client, challenge, repo)
		if err != nil {
			return nil, err
		}
		req, err = http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		res, err = client.Do(req)
		if err != nil {
			return nil, err
		}
	}
	body, _ := io.ReadAll(io.LimitReader(res.Body, 8<<20))
	if res.StatusCode != http.StatusOK {
		res.Body.Close()
		return nil, fmt.Errorf("registry returned %d", res.StatusCode)
	}
	var doc struct {
		Tags []string `json:"tags"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, err
	}
	out := append([]string{}, doc.Tags...)
	for pages := 0; pages < 10; pages++ {
		next := nextPageURL(res.Request.URL, res.Header.Get("Link"))
		if next == "" {
			break
		}
		req, err = http.NewRequestWithContext(ctx, http.MethodGet, next, nil)
		if err != nil {
			return nil, err
		}
		if auth := res.Request.Header.Get("Authorization"); auth != "" {
			req.Header.Set("Authorization", auth)
		}
		res.Body.Close()
		res, err = client.Do(req)
		if err != nil {
			return nil, err
		}
		body, _ = io.ReadAll(io.LimitReader(res.Body, 4<<20))
		if res.StatusCode != http.StatusOK {
			res.Body.Close()
			return nil, fmt.Errorf("registry returned %d", res.StatusCode)
		}
		doc = struct {
			Tags []string `json:"tags"`
		}{}
		if err := json.Unmarshal(body, &doc); err != nil {
			res.Body.Close()
			return nil, err
		}
		out = append(out, doc.Tags...)
	}
	res.Body.Close()
	if len(out) == 0 {
		return nil, fmt.Errorf("no tags listed")
	}
	return out, nil
}

// escapeRepoPath escapes each repository path segment.
func escapeRepoPath(repo string) string {
	parts := strings.Split(repo, "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	return strings.Join(parts, "/")
}

// validDigest reports a sha256 digest in canonical form.
func validDigest(digest string) bool {
	hexPart, ok := strings.CutPrefix(digest, "sha256:")
	if !ok || len(hexPart) != 64 {
		return false
	}
	for _, r := range hexPart {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return false
		}
	}
	return true
}

// validateTokenRealm refuses a token realm a registry could use for SSRF:
// it must be https (http only to a loopback test/dev registry), carry no
// credentials, and not name a metadata or private literal address.
func validateTokenRealm(realm string) error {
	u, err := url.Parse(realm)
	if err != nil || u.Hostname() == "" || u.User != nil {
		return fmt.Errorf("registry token realm is not allowed")
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if netsafe.BlockedMetadataHost(host) {
		return fmt.Errorf("registry token realm is not allowed")
	}
	if ip := netsafe.ParseIPLoose(host); ip != nil {
		if u.Scheme == "http" && ip.IsLoopback() {
			return nil
		}
		if err := netsafe.CheckIP(ip, false); err != nil {
			return fmt.Errorf("registry token realm is not allowed")
		}
	} else if netsafe.LooksLikeIP(host) {
		return fmt.Errorf("registry token realm is not allowed")
	}
	if u.Scheme == "https" {
		return nil
	}
	if u.Scheme == "http" && (host == "localhost" || host == "127.0.0.1" || host == "::1") {
		return nil
	}
	return fmt.Errorf("registry token realm is not allowed")
}

// nextPageURL resolves a Link rel="next" target against the current request
// and refuses anything off-origin, so a registry cannot bounce the bearer
// token (or an SSRF request) to another host.
func nextPageURL(current *url.URL, header string) string {
	next := nextLink(header)
	if next == "" || current == nil {
		return ""
	}
	u, err := current.Parse(next)
	if err != nil || u.User != nil || !strings.EqualFold(u.Scheme, current.Scheme) ||
		!strings.EqualFold(u.Host, current.Host) {
		return ""
	}
	return u.String()
}

func nextLink(header string) string {
	for _, part := range strings.Split(header, ",") {
		part = strings.TrimSpace(part)
		if !strings.Contains(part, `rel="next"`) {
			continue
		}
		start := strings.Index(part, "<")
		end := strings.Index(part, ">")
		if start >= 0 && end > start {
			return part[start+1 : end]
		}
	}
	return ""
}

func anonymousToken(ctx context.Context, client *http.Client, challenge, repo string) (string, error) {
	realm, service, _ := parseChallenge(challenge)
	if realm == "" {
		return "", fmt.Errorf("registry did not offer an anonymous token")
	}
	if err := validateTokenRealm(realm); err != nil {
		return "", err
	}
	// Pin the scope to this repository: a registry-supplied challenge must
	// not talk the token server into a broader grant (catalog, other repos).
	scope := "repository:" + repo + ":pull"
	u, err := url.Parse(realm)
	if err != nil {
		return "", err
	}
	q := u.Query()
	if service != "" {
		q.Set("service", service)
	}
	q.Set("scope", scope)
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", err
	}
	res, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("token request returned %d", res.StatusCode)
	}
	var doc struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return "", err
	}
	if doc.Token != "" {
		return doc.Token, nil
	}
	if doc.AccessToken == "" {
		return "", fmt.Errorf("token response was empty")
	}
	return doc.AccessToken, nil
}

func parseChallenge(h string) (realm, service, scope string) {
	h = strings.TrimSpace(h)
	if len(h) >= 6 && strings.EqualFold(h[:6], "Bearer") {
		h = strings.TrimSpace(h[6:])
	}
	// Split on commas outside quoted strings: a realm or scope may contain one.
	var parts []string
	var cur strings.Builder
	inQuote := false
	for _, r := range h {
		switch {
		case r == '"':
			inQuote = !inQuote
			cur.WriteRune(r)
		case r == ',' && !inQuote:
			parts = append(parts, cur.String())
			cur.Reset()
		default:
			cur.WriteRune(r)
		}
	}
	parts = append(parts, cur.String())
	for _, part := range parts {
		part = strings.TrimSpace(part)
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		v = strings.Trim(strings.TrimSpace(v), `"`)
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "realm":
			realm = v
		case "service":
			service = v
		case "scope":
			scope = v
		}
	}
	return realm, service, scope
}

// TagDigests looks up registry digests for a few tags. Missing or private tags are omitted.
func TagDigests(ctx context.Context, client *http.Client, imageRef string, tags []string) map[string]string {
	repo, _, ok := ImageName(imageRef)
	if !ok || len(tags) == 0 {
		return nil
	}
	if client == nil {
		client = notify.Client(notify.URLPolicy{})
	}
	out := map[string]string{}
	limit := len(tags)
	if limit > 4 {
		limit = 4
	}
	for _, tag := range tags[:limit] {
		if !validTag.MatchString(tag) {
			continue
		}
		digest := ""
		var err error
		if strings.HasPrefix(repo, "docker.io/") {
			digest, err = dockerHubDigest(ctx, client, strings.TrimPrefix(repo, "docker.io/"), tag)
		} else {
			host, path, _ := strings.Cut(repo, "/")
			digest, err = ociDigest(ctx, client, host, path, tag)
		}
		if err == nil && validDigest(digest) {
			out[tag] = digest
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func dockerHubDigest(ctx context.Context, client *http.Client, repo, tag string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, dockerHubBase+"/v2/repositories/"+escapeRepoPath(repo)+"/tags/"+url.PathEscape(tag), nil)
	if err != nil {
		return "", err
	}
	res, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("docker hub returned %d", res.StatusCode)
	}
	var doc struct {
		Digest string `json:"digest"`
		Images []struct {
			Digest string `json:"digest"`
		} `json:"images"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return "", err
	}
	if validDigest(doc.Digest) {
		return doc.Digest, nil
	}
	for _, img := range doc.Images {
		if validDigest(img.Digest) {
			return img.Digest, nil
		}
	}
	return "", fmt.Errorf("no digest")
}

func ociDigest(ctx context.Context, client *http.Client, host, repo, tag string) (string, error) {
	endpoint := "https://" + host + "/v2/" + escapeRepoPath(repo) + "/manifests/" + url.PathEscape(tag)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, application/vnd.docker.distribution.manifest.v2+json")
	res, err := client.Do(req)
	if err != nil {
		return "", err
	}
	if res.StatusCode == http.StatusUnauthorized {
		challenge := res.Header.Get("Www-Authenticate")
		res.Body.Close()
		token, err := anonymousToken(ctx, client, challenge, repo)
		if err != nil {
			return "", err
		}
		req, err = http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return "", err
		}
		req.Header.Set("Accept", "application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, application/vnd.docker.distribution.manifest.v2+json")
		req.Header.Set("Authorization", "Bearer "+token)
		res, err = client.Do(req)
		if err != nil {
			return "", err
		}
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20))
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("registry returned %d", res.StatusCode)
	}
	digest := res.Header.Get("Docker-Content-Digest")
	if !validDigest(digest) {
		return "", fmt.Errorf("no digest")
	}
	return digest, nil
}
