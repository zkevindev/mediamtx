// Package upgrade contains functions to upgrade the executable.
package upgrade

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"strconv"
	"strings"

	"github.com/minio/selfupdate"
)

const (
	gitRepo     = "https://github.com/bluenviron/mediamtx"
	downloadURL = "https://github.com/bluenviron/mediamtx/releases/download/%s/mediamtx_%s_%s_%s.%s"
	executable  = "mediamtx"
)

type releaseVersion struct {
	minor int
	patch int
}

func (v releaseVersion) String() string {
	return fmt.Sprintf("1.%d.%d", v.minor, v.patch)
}

func (v releaseVersion) greaterThan(other releaseVersion) bool {
	if v.minor != other.minor {
		return v.minor > other.minor
	}
	return v.patch > other.patch
}

func (v releaseVersion) greaterThanEqual(other releaseVersion) bool {
	return !other.greaterThan(v)
}

func parseReleaseVersion(s string) (releaseVersion, bool) {
	rest, ok := strings.CutPrefix(s, "v1.")
	if !ok {
		return releaseVersion{}, false
	}
	minorStr, patchStr, ok := strings.Cut(rest, ".")
	if !ok || minorStr == "" || patchStr == "" {
		return releaseVersion{}, false
	}
	for i := range len(minorStr) {
		if minorStr[i] < '0' || minorStr[i] > '9' {
			return releaseVersion{}, false
		}
	}
	for i := range len(patchStr) {
		if patchStr[i] < '0' || patchStr[i] > '9' {
			return releaseVersion{}, false
		}
	}
	minor, err := strconv.Atoi(minorStr)
	if err != nil {
		return releaseVersion{}, false
	}
	patch, err := strconv.Atoi(patchStr)
	if err != nil {
		return releaseVersion{}, false
	}
	return releaseVersion{minor: minor, patch: patch}, true
}

func latestRemoteVersion() (*releaseVersion, error) {
	return latestVersionAt(gitRepo)
}

// Only the HTTPS reference advertisement is needed. Parse Git's smart HTTP
// pkt-line response directly instead of linking go-git into the media server.
func latestVersionAt(repo string) (*releaseVersion, error) {
	u := strings.TrimRight(repo, "/") + "/info/refs?service=git-upload-pack"
	res, err := http.Get(u) //nolint:gosec
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected HTTP status code: %d", res.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		return nil, err
	}

	var latest *releaseVersion
	for len(body) >= 4 {
		n, parseErr := strconv.ParseUint(string(body[:4]), 16, 16)
		if parseErr != nil {
			return nil, fmt.Errorf("invalid git pkt-line length")
		}
		if n == 0 {
			body = body[4:]
			continue
		}
		if n < 4 || int(n) > len(body) {
			return nil, fmt.Errorf("truncated git pkt-line")
		}
		line := string(body[4:n])
		body = body[n:]

		if i := strings.IndexByte(line, 0); i >= 0 {
			line = line[:i]
		}
		line = strings.TrimRight(line, "\r\n")
		_, ref, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		tag, ok := strings.CutPrefix(ref, "refs/tags/")
		if !ok {
			continue
		}
		if v, valid := parseReleaseVersion(tag); valid && (latest == nil || v.greaterThan(*latest)) {
			vCopy := v
			latest = &vCopy
		}
	}
	if latest == nil {
		return nil, fmt.Errorf("no versions found")
	}
	return latest, nil
}

// Upgrade downloads the latest executable and replaces the current one with it.
func Upgrade(version, arch string) error {
	current, ok := parseReleaseVersion(version)
	if !ok {
		return fmt.Errorf("current version (%v) is not official and cannot be upgraded", version)
	}

	fmt.Println("getting latest version...")

	latest, err := latestRemoteVersion()
	if err != nil {
		return err
	}

	if current.greaterThanEqual(*latest) {
		fmt.Printf("current version (%v) is up to date\n", "v"+current.String())
		return nil
	}

	fmt.Printf("downloading version %v...\n", "v"+latest.String())

	ur := fmt.Sprintf(downloadURL, "v"+latest.String(), "v"+latest.String(), runtime.GOOS, arch, extension)

	res, err := http.Get(ur)
	if err != nil {
		return err
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("bad status code: %v", res.StatusCode)
	}

	exe, err := extractExecutable(res.Body)
	if err != nil {
		return err
	}

	err = selfupdate.Apply(bytes.NewReader(exe), selfupdate.Options{})
	if err != nil {
		return err
	}

	fmt.Printf("MediaMTX upgraded successfully from %v to %v.\n", "v"+current.String(), "v"+latest.String())
	return nil
}
