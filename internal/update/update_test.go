package update

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
)

func TestCompareFollowsSemanticVersioning(t *testing.T) {
	ordered := []string{
		"0.0.0-dev", "0.5.0-windows.1", "0.5.0-windows.2", "0.5.0", "v1.0.0", "1.1.0", "1.1.1", "1.2.0-rc.1", "1.2.0", "1.10.0", "2.0.0",
	}
	for i := range ordered {
		for j := range ordered {
			got, ok := Compare(ordered[i], ordered[j])
			want := 0
			if i < j {
				want = -1
			} else if i > j {
				want = 1
			}
			if !ok || got != want {
				t.Errorf("Compare(%s, %s) = %d %v, want %d", ordered[i], ordered[j], got, ok, want)
			}
		}
	}
	for _, bad := range []string{"dev", "", "1.2", "1.2.3.4", "01.2.3", "1.2.3-", "v", "1.x.0"} {
		if _, ok := Compare(bad, "1.0.0"); ok {
			t.Errorf("%q parsed as a version", bad)
		}
		if Newer(bad, "1.0.0") {
			t.Errorf("%q counts as newer", bad)
		}
	}
	if !Newer("1.1.1", "1.1.0") || Newer("1.1.0", "1.1.0") || Newer("1.0.0", "1.1.0") {
		t.Error("Newer is wrong")
	}
}

func TestDevelopmentBuildsDoNotUpdate(t *testing.T) {
	for version, want := range map[string]bool{"1.1.0": true, "1.2.0-rc.1": true, "dev": false, "0.0.0-dev": false, "": false} {
		if got := Enabled(version); got != want {
			t.Errorf("Enabled(%q) = %v, want %v", version, got, want)
		}
	}
}

// fakeGitHub serves a release list and its files over HTTPS.
func fakeGitHub(t *testing.T, files map[string][]byte, release func(base string) string) (*Client, string) {
	t.Helper()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") != userAgent {
			http.Error(w, "no user agent", http.StatusBadRequest)
			return
		}
		switch {
		case r.URL.Path == "/latest":
			fmt.Fprint(w, release("https://"+r.Host))
		case strings.HasPrefix(r.URL.Path, "/redirect/"):
			http.Redirect(w, r, "/files/"+strings.TrimPrefix(r.URL.Path, "/redirect/"), http.StatusFound)
		case strings.HasPrefix(r.URL.Path, "/files/"):
			data, ok := files[strings.TrimPrefix(r.URL.Path, "/files/")]
			if !ok {
				http.NotFound(w, r)
				return
			}
			w.Write(data)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	host := strings.Split(strings.TrimPrefix(server.URL, "https://"), ":")[0]
	client := &Client{LatestURL: server.URL + "/latest", AllowHost: func(h string) bool { return h == host }}
	http := server.Client()
	http.CheckRedirect = client.httpClient().CheckRedirect
	client.HTTP = http
	return client, server.URL
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func TestLatestAndVerifiedDownload(t *testing.T) {
	exe := []byte("MZ new doubletake")
	client, base := fakeGitHub(t, map[string][]byte{"doubletake.exe": exe}, func(string) string {
		return `{"tag_name":"v1.2.0","html_url":"https://github.com/` + Repository + `/releases/tag/v1.2.0","assets":[]}`
	})
	release, err := client.Latest(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if release.Version() != "1.2.0" || !strings.HasPrefix(release.Page, PageURLPrefix) {
		t.Fatalf("release = %+v", release)
	}

	dir := t.TempDir()
	good := Asset{Name: "doubletake.exe", URL: base + "/redirect/doubletake.exe", Size: int64(len(exe)), Digest: digest(exe)}
	path, err := client.Download(t.Context(), good, dir)
	if err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(path); string(data) != string(exe) {
		t.Fatalf("downloaded %q", data)
	}

	for name, asset := range map[string]Asset{
		"wrong checksum": {Name: "doubletake.exe", URL: good.URL, Size: good.Size, Digest: digest([]byte("other"))},
		"no checksum":    {Name: "doubletake.exe", URL: good.URL, Size: good.Size},
		"wrong size":     {Name: "doubletake.exe", URL: good.URL, Size: good.Size + 1, Digest: good.Digest},
		"plain http":     {Name: "doubletake.exe", URL: strings.Replace(good.URL, "https:", "http:", 1), Size: good.Size, Digest: good.Digest},
		"path in name":   {Name: `..\doubletake.exe`, URL: good.URL, Size: good.Size, Digest: good.Digest},
		"missing file":   {Name: "doubletake.exe", URL: base + "/files/gone.exe", Size: good.Size, Digest: good.Digest},
	} {
		dir := t.TempDir()
		if _, err := client.Download(t.Context(), asset, dir); err == nil {
			t.Errorf("%s: download was accepted", name)
		}
		if entries, _ := os.ReadDir(dir); len(entries) != 0 {
			t.Errorf("%s: left %d file(s) behind", name, len(entries))
		}
	}
}

func TestRejectsDraftsAndUnversionedReleases(t *testing.T) {
	for name, body := range map[string]string{
		"draft":       `{"tag_name":"v1.2.0","draft":true}`,
		"pre-release": `{"tag_name":"v1.2.0","prerelease":true}`,
		"no version":  `{"tag_name":"nightly"}`,
		"not JSON":    `<html>`,
	} {
		client, _ := fakeGitHub(t, nil, func(string) string { return body })
		if _, err := client.Latest(t.Context()); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	client, _ := fakeGitHub(t, nil, func(string) string {
		return `{"tag_name":"v1.2.0","html_url":"https://evil.example/releases"}`
	})
	release, err := client.Latest(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(release.Page, PageURLPrefix) {
		t.Fatalf("an untrusted release page was kept: %s", release.Page)
	}
}

func TestOnlyGitHubIsTrustedByDefault(t *testing.T) {
	var c Client
	for raw, want := range map[string]bool{
		"https://github.com/" + Repository + "/releases/download/v1/doubletake.exe": true,
		"https://release-assets.githubusercontent.com/x":                            true,
		"https://objects.githubusercontent.com/x":                                   true,
		"http://github.com/x":                 false,
		"https://github.com.evil.example/x":   false,
		"https://evilgithubusercontent.com/x": false,
		"https://user@github.com/x":           false,
		"https://github.com:8443/x":           false,
	} {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		if got := c.trustedURL(u); got != want {
			t.Errorf("trustedURL(%s) = %v, want %v", raw, got, want)
		}
	}
	// A real download address must point into this repository's releases.
	dir := t.TempDir()
	other := Asset{Name: "doubletake.exe", URL: "https://github.com/someone/else/releases/download/v1/doubletake.exe", Size: 1, Digest: digest([]byte("x"))}
	if _, err := c.Download(t.Context(), other, dir); err == nil || !strings.Contains(err.Error(), "refusing") {
		t.Fatalf("download from another repository: %v", err)
	}
}
