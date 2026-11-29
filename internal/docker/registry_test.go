package docker

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestSplitImageRef(t *testing.T) {
	cases := []struct{ ref, host, repo string }{
		{"ghcr.io/speedupmaster/compose-panel:latest", "ghcr.io", "speedupmaster/compose-panel"},
		{"nginx:1.27", "registry-1.docker.io", "library/nginx"},
		{"bitnami/redis", "registry-1.docker.io", "bitnami/redis"},
		{"localhost:5000/cp@sha256:abc", "localhost:5000", "cp"},
		{"registry.example.com:8443/a/b/c:tag", "registry.example.com:8443", "a/b/c"},
	}
	for _, c := range cases {
		h, r := SplitImageRef(c.ref)
		if h != c.host || r != c.repo {
			t.Errorf("SplitImageRef(%q) = %q, %q; want %q, %q", c.ref, h, r, c.host, c.repo)
		}
	}
}

func TestRegistryTagsTokenFlowAndPaging(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/token":
			if r.URL.Query().Get("scope") != "repository:o/p:pull" || r.URL.Query().Get("service") != "test" {
				http.Error(w, "bad scope", 400)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"token": "tok"})
		case r.URL.Path == "/v2/o/p/tags/list":
			if r.Header.Get("Authorization") != "Bearer tok" {
				w.Header().Set("WWW-Authenticate", `Bearer realm="`+srv.URL+`/token",service="test",scope="repository:o/p:pull"`)
				w.WriteHeader(401)
				return
			}
			if r.URL.Query().Get("last") == "" {
				w.Header().Set("Link", `</v2/o/p/tags/list?n=1000&last=1.0.0>; rel="next"`)
				_ = json.NewEncoder(w).Encode(map[string]any{"tags": []string{"latest", "1.0.0"}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"tags": []string{"1.1.0"}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://") // 127.0.0.1:port → plain http
	tags, err := RegistryTags(context.Background(), srv.Client(), host+"/o/p:latest", nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"latest", "1.0.0", "1.1.0"}; !reflect.DeepEqual(tags, want) {
		t.Fatalf("tags = %v, want %v", tags, want)
	}
}

func TestNextLinkStaysOnHost(t *testing.T) {
	base := "https://ghcr.io"
	if got := nextLink(base, `<https://evil.example/v2/x>; rel="next"`); got != "" {
		t.Fatalf("followed foreign link: %q", got)
	}
	if got := nextLink(base, `</v2/o/p/tags/list?last=a>; rel="next"`); got != base+"/v2/o/p/tags/list?last=a" {
		t.Fatalf("relative link = %q", got)
	}
}
