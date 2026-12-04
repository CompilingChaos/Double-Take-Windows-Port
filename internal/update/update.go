// Package update finds new DoubleTake releases on GitHub and downloads them
// safely.
//
// Trust model: the release list comes from api.github.com over HTTPS, and
// GitHub reports a SHA-256 digest for every release file. A download is
// only kept when its size and SHA-256 match what the API reported, so a
// file damaged or swapped on the way, or on a download mirror, is rejected.
// Downloads are only followed to GitHub's own hosts, over HTTPS. What this
// cannot protect against is a release published from the repository itself
// (for example with a stolen GitHub account): the releases are not code
// signed, so the repository is the root of trust, exactly as when the user
// downloads DoubleTake by hand.
package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Repository is the GitHub repository DoubleTake updates from.
const Repository = "CompilingChaos/Double-Take-Windows-Port"

const (
	latestURL = "https://api.github.com/repos/" + Repository + "/releases/latest"
	// PageURLPrefix is how every release page of Repository starts.
	PageURLPrefix   = "https://github.com/" + Repository + "/releases/"
	downloadPrefix  = "/" + Repository + "/releases/download/"
	maxAPIResponse  = 4 << 20
	maxAssetSize    = 256 << 20
	userAgent       = "DoubleTake-updater"
	maxRedirects    = 5
	digestAlgorithm = "sha256:"
)

// Asset is one file attached to a release.
type Asset struct {
	Name   string `json:"name"`
	URL    string `json:"browser_download_url"`
	Size   int64  `json:"size"`
	Digest string `json:"digest"`
}

// Release is a published GitHub release.
type Release struct {
	Tag        string  `json:"tag_name"`
	Page       string  `json:"html_url"`
	Draft      bool    `json:"draft"`
	Prerelease bool    `json:"prerelease"`
	Assets     []Asset `json:"assets"`
}

// Version is the release's version without the leading v, as DoubleTake
// reports its own version.
func (r *Release) Version() string { return strings.TrimPrefix(r.Tag, "v") }

// Asset returns the release file with the given name.
func (r *Release) Asset(name string) (Asset, bool) {
	for _, asset := range r.Assets {
		if asset.Name == name {
			return asset, true
		}
	}
	return Asset{}, false
}

// Enabled reports whether a build with this version should look for
// updates. Development builds are left alone.
func Enabled(version string) bool {
	v, ok := parseVersion(version)
	return ok && !strings.Contains(strings.ToLower(v.pre), "dev")
}

// Newer reports whether candidate is a later version than current. Versions
// that are not semantic versions are never newer.
func Newer(candidate, current string) bool {
	order, ok := Compare(candidate, current)
	return ok && order > 0
}

// Compare orders two versions the way semantic versioning does: -1, 0 or 1.
// ok is false when either is not a semantic version, such as "dev".
func Compare(a, b string) (order int, ok bool) {
	va, okA := parseVersion(a)
	vb, okB := parseVersion(b)
	if !okA || !okB {
		return 0, false
	}
	for i := range va.core {
		if va.core[i] != vb.core[i] {
			if va.core[i] < vb.core[i] {
				return -1, true
			}
			return 1, true
		}
	}
	return comparePrerelease(va.pre, vb.pre), true
}

type version struct {
	core [3]uint64
	pre  string
}

func parseVersion(value string) (version, bool) {
	value = strings.TrimPrefix(strings.TrimSpace(value), "v")
	if i := strings.IndexByte(value, '+'); i >= 0 {
		value = value[:i]
	}
	var v version
	if i := strings.IndexByte(value, '-'); i >= 0 {
		v.pre = value[i+1:]
		value = value[:i]
		if v.pre == "" {
			return version{}, false
		}
	}
	parts := strings.Split(value, ".")
	if len(parts) != 3 {
		return version{}, false
	}
	for i, part := range parts {
		n, err := strconv.ParseUint(part, 10, 64)
		if err != nil || part == "" || (len(part) > 1 && part[0] == '0') {
			return version{}, false
		}
		v.core[i] = n
	}
	return v, true
}

// comparePrerelease follows semver: no pre-release sorts after any
// pre-release; numeric fields compare as numbers and before text fields.
func comparePrerelease(a, b string) int {
	switch {
	case a == b:
		return 0
	case a == "":
		return 1
	case b == "":
		return -1
	}
	fa, fb := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(fa) && i < len(fb); i++ {
		na, errA := strconv.ParseUint(fa[i], 10, 64)
		nb, errB := strconv.ParseUint(fb[i], 10, 64)
		switch {
		case errA == nil && errB == nil:
			if na != nb {
				if na < nb {
					return -1
				}
				return 1
			}
		case errA == nil:
			return -1
		case errB == nil:
			return 1
		default:
			if c := strings.Compare(fa[i], fb[i]); c != 0 {
				return c
			}
		}
	}
	switch {
	case len(fa) < len(fb):
		return -1
	case len(fa) > len(fb):
		return 1
	}
	return 0
}

// testServer is empty in every release build. An end-to-end test build sets
// it at link time (-ldflags "-X doubletake/internal/update.testServer=...")
// to point the updater at a local stand-in for GitHub, which may use plain
// HTTP. Nothing can change it while DoubleTake runs.
var testServer string

// Client talks to GitHub. The zero value is ready to use.
type Client struct {
	// HTTP is used for every request; nil means a client with sensible
	// timeouts that only follows redirects to GitHub over HTTPS.
	HTTP *http.Client
	// LatestURL overrides the API address, for tests.
	LatestURL string
	// AllowHost overrides which download hosts are trusted, for tests.
	AllowHost func(host string) bool
}

func (c *Client) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{
		Timeout: 15 * time.Minute,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return errors.New("too many redirects")
			}
			if !c.trustedURL(req.URL) {
				return fmt.Errorf("refusing redirect to %s", req.URL.Redacted())
			}
			return nil
		},
	}
}

// trustedURL accepts HTTPS addresses on GitHub and its download hosts.
func (c *Client) trustedURL(u *url.URL) bool {
	if testServer != "" && c.AllowHost == nil {
		server, err := url.Parse(testServer)
		return err == nil && u.Scheme == server.Scheme && u.Host == server.Host && u.User == nil
	}
	if u.Scheme != "https" || u.User != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if c.AllowHost != nil {
		return c.AllowHost(host)
	}
	if u.Port() != "" {
		return false
	}
	return host == "github.com" || host == "api.github.com" || strings.HasSuffix(host, ".githubusercontent.com")
}

// Latest returns the newest published, non-pre-release release.
func (c *Client) Latest(ctx context.Context) (*Release, error) {
	address := latestURL
	if testServer != "" {
		address = testServer + "/latest"
	}
	if c.LatestURL != "" {
		address = c.LatestURL
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", userAgent)
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return nil, fmt.Errorf("look for updates: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("look for updates: GitHub answered %s", resp.Status)
	}
	var release Release
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxAPIResponse)).Decode(&release); err != nil {
		return nil, fmt.Errorf("look for updates: %w", err)
	}
	if release.Draft || release.Prerelease {
		return nil, errors.New("look for updates: GitHub returned a draft or pre-release")
	}
	if _, ok := parseVersion(release.Tag); !ok {
		return nil, fmt.Errorf("look for updates: release %q has no version number", release.Tag)
	}
	if !strings.HasPrefix(release.Page, PageURLPrefix) {
		release.Page = PageURLPrefix + "latest"
	}
	return &release, nil
}

// Download saves asset into dir under its own name and returns the path.
// The file is only kept when its size and SHA-256 match the release.
func (c *Client) Download(ctx context.Context, asset Asset, dir string) (string, error) {
	name := asset.Name
	if name == "" || name != filepath.Base(name) || strings.ContainsAny(name, `\/:`) {
		return "", fmt.Errorf("download: unusable file name %q", name)
	}
	if asset.Size <= 0 || asset.Size > maxAssetSize {
		return "", fmt.Errorf("download %s: unexpected size %d", name, asset.Size)
	}
	want, err := parseDigest(asset.Digest)
	if err != nil {
		return "", fmt.Errorf("download %s: %w", name, err)
	}
	source, err := url.Parse(asset.URL)
	if err != nil || !c.trustedURL(source) || (c.AllowHost == nil && testServer == "" && (source.Hostname() != "github.com" || !strings.HasPrefix(source.Path, downloadPrefix))) {
		return "", fmt.Errorf("download %s: refusing address %q", name, asset.URL)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, source.String(), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/octet-stream")
	req.Header.Set("User-Agent", userAgent)
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return "", fmt.Errorf("download %s: %w", name, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download %s: server answered %s", name, resp.Status)
	}

	final := filepath.Join(dir, name)
	partial := final + ".partial"
	_ = os.Remove(partial)
	out, err := os.OpenFile(partial, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o755)
	if err != nil {
		return "", fmt.Errorf("download %s: %w", name, err)
	}
	keep := false
	defer func() {
		if !keep {
			_ = os.Remove(partial)
		}
	}()
	hash := sha256.New()
	written, err := io.Copy(io.MultiWriter(out, hash), io.LimitReader(resp.Body, asset.Size+1))
	if err == nil {
		err = out.Sync()
	}
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "", fmt.Errorf("download %s: %w", name, err)
	}
	if written != asset.Size {
		return "", fmt.Errorf("download %s: got %d bytes, the release lists %d", name, written, asset.Size)
	}
	if got := hash.Sum(nil); !equalBytes(got, want) {
		return "", fmt.Errorf("download %s: the SHA-256 checksum does not match the release, so the file was discarded", name)
	}
	_ = os.Remove(final)
	if err := os.Rename(partial, final); err != nil {
		return "", fmt.Errorf("download %s: %w", name, err)
	}
	keep = true
	return final, nil
}

func parseDigest(digest string) ([]byte, error) {
	if !strings.HasPrefix(digest, digestAlgorithm) {
		return nil, errors.New("the release lists no SHA-256 checksum for this file")
	}
	sum, err := hex.DecodeString(strings.TrimPrefix(digest, digestAlgorithm))
	if err != nil || len(sum) != sha256.Size {
		return nil, errors.New("the release lists an invalid SHA-256 checksum")
	}
	return sum, nil
}

func equalBytes(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	var diff byte
	for i := range a {
		diff |= a[i] ^ b[i]
	}
	return diff == 0
}
