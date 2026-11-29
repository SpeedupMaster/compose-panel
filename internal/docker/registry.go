package docker

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

// SplitImageRef splits an image reference into registry host and repository
// path as the registry API expects them ("docker.io" maps to registry-1 and
// single-component Docker Hub names get the "library/" prefix). Tag and
// digest are dropped.
func SplitImageRef(ref string) (host, repo string) {
	name, _, _ := strings.Cut(ref, "@")
	if i := strings.LastIndex(name, ":"); i > strings.LastIndex(name, "/") {
		name = name[:i]
	}
	first, rest, found := strings.Cut(name, "/")
	if found && (strings.ContainsAny(first, ".:") || first == "localhost") {
		host, repo = first, rest
	} else {
		host, repo = "docker.io", name
	}
	if host == "docker.io" || host == "index.docker.io" {
		host = "registry-1.docker.io"
		if !strings.Contains(repo, "/") {
			repo = "library/" + repo
		}
	}
	return host, repo
}

func registryScheme(host string) string {
	h := host
	if i := strings.LastIndex(h, ":"); i > 0 {
		h = h[:i]
	}
	if h == "localhost" || h == "127.0.0.1" || h == "[::1]" || strings.HasSuffix(h, ".localhost") {
		return "http"
	}
	return "https"
}

var challengeParam = regexp.MustCompile(`(\w+)="([^"]*)"`)

// RegistryTags lists every tag of ref's repository directly from the
// registry (Docker Registry HTTP API v2). It handles the anonymous / basic
// bearer-token challenge used by GHCR, Docker Hub and most other registries.
func RegistryTags(ctx context.Context, hc *http.Client, ref string, auth *RegistryAuth) ([]string, error) {
	host, repo := SplitImageRef(ref)
	base := registryScheme(host) + "://" + host
	next := base + "/v2/" + repo + "/tags/list?n=1000"
	var token string
	var tags []string
	for page := 0; next != "" && page < 20; page++ {
		resp, err := registryGet(ctx, hc, next, token, auth)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode == http.StatusUnauthorized && token == "" {
			challenge := resp.Header.Get("WWW-Authenticate")
			resp.Body.Close()
			token, err = registryToken(ctx, hc, challenge, auth)
			if err != nil {
				return nil, err
			}
			resp, err = registryGet(ctx, hc, next, token, auth)
			if err != nil {
				return nil, err
			}
		}
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		resp.Body.Close()
		if resp.StatusCode >= 400 {
			return nil, fmt.Errorf("registry %s: %s", host, httpErrText(resp.StatusCode, data))
		}
		var out struct {
			Tags []string `json:"tags"`
		}
		if err := json.Unmarshal(data, &out); err != nil {
			return nil, fmt.Errorf("registry %s: %w", host, err)
		}
		tags = append(tags, out.Tags...)
		next = nextLink(base, resp.Header.Get("Link"))
	}
	return tags, nil
}

func registryGet(ctx context.Context, hc *http.Client, u, token string, auth *RegistryAuth) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	switch {
	case token != "":
		req.Header.Set("Authorization", "Bearer "+token)
	case auth != nil && auth.Username != "":
		req.SetBasicAuth(auth.Username, auth.Password)
	}
	return hc.Do(req)
}

func registryToken(ctx context.Context, hc *http.Client, challenge string, auth *RegistryAuth) (string, error) {
	scheme, params, _ := strings.Cut(challenge, " ")
	if !strings.EqualFold(scheme, "Bearer") {
		return "", fmt.Errorf("registry requires %s authentication", scheme)
	}
	p := map[string]string{}
	for _, m := range challengeParam.FindAllStringSubmatch(params, -1) {
		p[strings.ToLower(m[1])] = m[2]
	}
	if p["realm"] == "" {
		return "", fmt.Errorf("registry auth challenge has no realm")
	}
	q := url.Values{}
	if p["service"] != "" {
		q.Set("service", p["service"])
	}
	if p["scope"] != "" {
		q.Set("scope", p["scope"])
	}
	req, err := http.NewRequestWithContext(ctx, "GET", p["realm"]+"?"+q.Encode(), nil)
	if err != nil {
		return "", err
	}
	if auth != nil && auth.Username != "" {
		req.SetBasicAuth(auth.Username, auth.Password)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 400 {
		return "", fmt.Errorf("registry token: %s", httpErrText(resp.StatusCode, data))
	}
	var out struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return "", fmt.Errorf("registry token: %w", err)
	}
	if out.Token == "" {
		out.Token = out.AccessToken
	}
	if out.Token == "" {
		return "", fmt.Errorf("registry token: empty token")
	}
	return out.Token, nil
}

var linkNext = regexp.MustCompile(`<([^>]+)>\s*;\s*rel="?next"?`)

func nextLink(base, header string) string {
	m := linkNext.FindStringSubmatch(header)
	if m == nil {
		return ""
	}
	if strings.HasPrefix(m[1], "/") {
		return base + m[1]
	}
	if strings.HasPrefix(m[1], base+"/") {
		return m[1]
	}
	return "" // never follow a link to another host
}

func httpErrText(status int, data []byte) string {
	msg := strings.TrimSpace(string(data))
	if len(msg) > 200 {
		msg = msg[:200]
	}
	if msg == "" {
		return http.StatusText(status)
	}
	return fmt.Sprintf("%d %s", status, msg)
}
