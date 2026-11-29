package server

import (
	"reflect"
	"testing"
)

func TestReleaseNewer(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"1.1.0", "1.2.0", true},
		{"1.1.0", "v1.1.1", true},
		{"1.9.0", "1.10.0", true},
		{"1.1.0", "1.1.0", false},
		{"1.2.0", "1.1.9", false},
		{"dev", "1.0.0", true},
		{"1.0.0", "", false},
		{"1.0.0", "latest", false},
	}
	for _, c := range cases {
		if got := releaseNewer(c.a, c.b); got != c.want {
			t.Errorf("releaseNewer(%q, %q) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

func TestLatestRelease(t *testing.T) {
	tags := []string{"latest", "1.0.0", "v1.10.0", "1.9.3", "1.11.0-rc1", "main", "sha-abc"}
	if got := latestRelease(tags); got != "1.10.0" {
		t.Fatalf("latestRelease = %q, want 1.10.0", got)
	}
	if got := latestRelease([]string{"latest"}); got != "" {
		t.Fatalf("latestRelease without releases = %q, want empty", got)
	}
}

func TestImageTag(t *testing.T) {
	cases := map[string]string{
		"ghcr.io/o/p:latest":        "latest",
		"ghcr.io/o/p:1.2.3":         "1.2.3",
		"ghcr.io/o/p":               "latest",
		"localhost:5000/p":          "latest",
		"localhost:5000/p:2":        "2",
		"ghcr.io/o/p:1.0@sha256:ab": "1.0",
	}
	for ref, want := range cases {
		if got := imageTag(ref); got != want {
			t.Errorf("imageTag(%q) = %q, want %q", ref, got, want)
		}
	}
}

func TestSelfInfoRunsDigest(t *testing.T) {
	si := &selfInfo{RepoDigests: []string{"ghcr.io/o/p@sha256:aaa", "ghcr.io/o/p@sha256:bbb"}}
	if !si.runsDigest("sha256:bbb") || si.runsDigest("sha256:ccc") || si.runsDigest("") {
		t.Fatal("runsDigest mismatch")
	}
}

func TestHelperBinds(t *testing.T) {
	si := &selfInfo{
		DockerSock:  "/var/run/docker.sock",
		WorkingDir:  "/opt/compose-panel/deploy",
		ConfigFiles: []string{"/opt/compose-panel/deploy/docker-compose.yml", "/srv/extra/override.yml"},
		EnvFiles:    []string{"/opt/compose-panel/deploy/.env"},
	}
	want := []string{
		"/var/run/docker.sock:/var/run/docker.sock",
		"/opt/compose-panel/deploy:/opt/compose-panel/deploy:ro",
		"/srv/extra:/srv/extra:ro",
	}
	if got := helperBinds(si); !reflect.DeepEqual(got, want) {
		t.Fatalf("helperBinds = %v, want %v", got, want)
	}
}

func TestManualCommand(t *testing.T) {
	si := &selfInfo{WorkingDir: "/opt/compose-panel/deploy", Service: "panel"}
	want := "cd /opt/compose-panel/deploy && docker compose pull panel && docker compose up -d panel"
	if got := si.manualCommand(); got != want {
		t.Fatalf("manualCommand = %q", got)
	}
	si.LocalBuild = true
	if got := si.manualCommand(); got != "cd /opt/compose-panel/deploy && git pull && docker compose up -d --build panel" {
		t.Fatalf("local build manualCommand = %q", got)
	}
}

func TestRepoDigestsFor(t *testing.T) {
	digests := []string{"localhost:5000/compose-panel@sha256:aaa", "ghcr.io/o/p@sha256:bbb", "nginx@sha256:ccc"}
	if got := repoDigestsFor("compose-panel:latest", digests); len(got) != 0 {
		t.Fatalf("local build matched %v", got)
	}
	if got := repoDigestsFor("ghcr.io/o/p:latest", digests); !reflect.DeepEqual(got, []string{"ghcr.io/o/p@sha256:bbb"}) {
		t.Fatalf("ghcr = %v", got)
	}
	if got := repoDigestsFor("docker.io/library/nginx:1", digests); !reflect.DeepEqual(got, []string{"nginx@sha256:ccc"}) {
		t.Fatalf("docker hub = %v", got)
	}
}
