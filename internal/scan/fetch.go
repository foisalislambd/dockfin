package scan

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/dockfin/dockfin/internal/git"
	"github.com/dockfin/dockfin/internal/notify"
)

// Repo is a GitHub or GitLab repository Dockfin can list without cloning.
type Repo struct {
	Host  string
	Owner string
	Name  string
}

// ParseRepo accepts owner/name and https git URLs.
func ParseRepo(raw string) (Repo, error) {
	raw = strings.TrimSpace(raw)
	raw = strings.TrimSuffix(strings.TrimSuffix(raw, "/"), ".git")
	if strings.HasPrefix(raw, "git@") {
		// git@host:owner/name becomes an ssh URL without touching the colon in https://.
		raw = "ssh://" + strings.Replace(raw, ":", "/", 1)
	}
	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil || u.Hostname() == "" {
			return Repo{}, fmt.Errorf("could not parse repository")
		}
		scheme := strings.ToLower(u.Scheme)
		switch scheme {
		case "https", "http", "ssh", "git":
		default:
			return Repo{}, fmt.Errorf("could not parse repository")
		}
		// Userinfo is how a URL disguises its host (https://github.com@evil
		// is host evil, and the scan token would go there). Only the plain
		// ssh user is accepted, and never a password.
		if u.User != nil {
			if _, hasPassword := u.User.Password(); hasPassword || u.User.Username() != "git" ||
				(scheme != "ssh" && scheme != "git") {
				return Repo{}, fmt.Errorf("could not parse repository")
			}
		}
		// A non-default port cannot be carried into the API base, and
		// silently dropping it would send the token to a different service
		// on the same host.
		if port := u.Port(); port != "" {
			def := map[string]string{"https": "443", "http": "80", "ssh": "22", "git": "9418"}[scheme]
			if port != def {
				return Repo{}, fmt.Errorf("repository port is not supported")
			}
		}
		host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
		if strings.HasPrefix(host, "-") || git.BlockedFetchHost(host) {
			return Repo{}, fmt.Errorf("repository host is not allowed")
		}
		// Split the escaped path so %2F cannot shift owner/name boundaries.
		parts := strings.Split(strings.Trim(u.EscapedPath(), "/"), "/")
		if len(parts) < 2 {
			return Repo{}, fmt.Errorf("repository needs an owner and a name")
		}
		owner, err1 := url.PathUnescape(parts[0])
		name, err2 := url.PathUnescape(parts[1])
		if err1 != nil || err2 != nil || !validRepoPart(owner) || !validRepoPart(name) {
			return Repo{}, fmt.Errorf("repository needs an owner and a name")
		}
		return Repo{Host: host, Owner: owner, Name: name}, nil
	}
	if strings.HasPrefix(raw, "/") || strings.Contains(raw, `\`) {
		return Repo{}, fmt.Errorf("repository must look like owner/name")
	}
	parts := strings.Split(strings.Trim(raw, "/"), "/")
	if len(parts) != 2 || !validRepoPart(parts[0]) || !validRepoPart(parts[1]) {
		return Repo{}, fmt.Errorf("repository must look like owner/name")
	}
	return Repo{Host: "github.com", Owner: parts[0], Name: parts[1]}, nil
}

// validRepoPart is one owner or repository path segment.
func validRepoPart(s string) bool {
	if s == "" || len(s) > 128 || s == "." || strings.Contains(s, "..") {
		return false
	}
	for _, r := range s {
		ok := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' ||
			r == '.' || r == '_' || r == '-'
		if !ok {
			return false
		}
	}
	return true
}

// ListPaths returns file paths at ref. GitHub uses the trees API. GitLab uses the repository tree API.
func ListPaths(ctx context.Context, repo Repo, ref, token string) ([]string, error) {
	repo.Host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(repo.Host)), ".")
	if repo.Host == "" || strings.ContainsAny(repo.Host, "@/\\ \t\r\n") || !validRepoPart(repo.Owner) || !validRepoPart(repo.Name) {
		return nil, fmt.Errorf("could not parse repository")
	}
	if err := (notify.URLPolicy{}).ValidateHTTPURL("https://" + repo.Host); err != nil {
		return nil, err
	}
	// notify.Client re-checks every dial (DNS rebinding, redirects to
	// private addresses) and strips token headers on cross-host redirects.
	client := notify.Client(notify.URLPolicy{})
	ref = strings.TrimSpace(ref)
	if ref == "" {
		ref = "HEAD"
	}
	switch repo.Host {
	case "github.com":
		return githubTree(ctx, client, repo, ref, token)
	default:
		return gitlabTree(ctx, client, repo, ref, token)
	}
}

func githubTree(ctx context.Context, client *http.Client, repo Repo, ref, token string) ([]string, error) {
	u := fmt.Sprintf("https://api.github.com/repos/%s/%s/git/trees/%s?recursive=1", url.PathEscape(repo.Owner), url.PathEscape(repo.Name), url.PathEscape(ref))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "dockfin")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, (8<<20)+1))
	if len(raw) > 8<<20 {
		return nil, fmt.Errorf("github tree response too large")
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, fmt.Errorf("github tree returned HTTP %d", res.StatusCode)
	}
	var body struct {
		Tree []struct {
			Path string `json:"path"`
			Type string `json:"type"`
		} `json:"tree"`
		Truncated bool `json:"truncated"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, err
	}
	var paths []string
	for _, item := range body.Tree {
		if item.Type == "blob" || item.Type == "" {
			paths = append(paths, item.Path)
		}
	}
	return paths, nil
}

func gitlabTree(ctx context.Context, client *http.Client, repo Repo, ref, token string) ([]string, error) {
	project := url.PathEscape(repo.Owner + "/" + repo.Name)
	base := "https://" + repo.Host
	var paths []string
	page := 1
	for page <= 20 {
		u := fmt.Sprintf("%s/api/v4/projects/%s/repository/tree?recursive=true&per_page=100&page=%d&ref=%s", base, project, page, url.QueryEscape(ref))
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		if token != "" {
			req.Header.Set("PRIVATE-TOKEN", token)
		}
		res, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		raw, _ := io.ReadAll(io.LimitReader(res.Body, (4<<20)+1))
		res.Body.Close()
		if len(raw) > 4<<20 {
			return nil, fmt.Errorf("gitlab tree response too large")
		}
		if res.StatusCode < 200 || res.StatusCode >= 300 {
			return nil, fmt.Errorf("gitlab tree returned HTTP %d", res.StatusCode)
		}
		var items []struct {
			Path string `json:"path"`
			Type string `json:"type"`
		}
		if err := json.Unmarshal(raw, &items); err != nil {
			return nil, err
		}
		if len(items) == 0 {
			break
		}
		for _, item := range items {
			if item.Type == "blob" || item.Type == "" {
				paths = append(paths, item.Path)
			}
		}
		if len(items) < 100 {
			break
		}
		page++
	}
	return paths, nil
}
