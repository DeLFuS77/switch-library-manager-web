package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	"golang.org/x/crypto/blake2b"

	"github.com/dtrunk90/switch-library-manager-web/internal/selfupdate"
)

var sums = func() string {
	list := ""
	for i, system := range []string{"windows-x64.zip", "windows-arm64.zip", "macos-apple.tar.gz", "macos-intel.tar.gz", "linux-x64.tar.gz", "linux-arm64.tar.gz"} {
		list += strings.Repeat(string(rune('a'+i)), 64) + "  switch-library-manager-web-" + system + "\n"
	}
	return list
}()

// release gives the files of a release signed with a key of the test, and the key.
func release(t *testing.T, listed string, published string) (func(string) ([]byte, error), []selfupdate.PublicKey) {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	id := [8]byte{1, 2, 3, 4, 5, 6, 7, 8}
	hash := blake2b.Sum512([]byte(listed))
	file := ed25519.Sign(private, hash[:])
	comment := selfupdate.Comment("2.0.59")
	global := ed25519.Sign(private, append(append([]byte{}, file...), comment...))
	head := append(append([]byte("ED"), id[:]...), file...)
	signature := "untrusted comment: test\n" + base64.StdEncoding.EncodeToString(head) + "\ntrusted comment: " + comment + "\n" +
		base64.StdEncoding.EncodeToString(global) + "\n"
	files := map[string]string{
		downloads + "2.0.59/SHA256SUMS.txt":         listed,
		downloads + "2.0.59/SHA256SUMS.txt.minisig": signature,
		releases + "2.0.59":                         published,
	}
	return func(url string) ([]byte, error) {
		if text, ok := files[url]; ok {
			return []byte(text), nil
		}
		return nil, errors.New("not found: " + url)
	}, []selfupdate.PublicKey{{ID: id, Key: public}}
}

func TestPackagesOfAVersion(t *testing.T) {
	get, keys := release(t, sums, `{"published_at":"2026-12-28T10:00:00Z"}`)
	files, err := packagesOf("2.0.59", get, keys)
	if err != nil {
		t.Fatal(err)
	}
	folder := "winget/manifests/d/DeLFuS77/SwitchLibraryManagerWeb/2.0.59/DeLFuS77.SwitchLibraryManagerWeb"
	for path, want := range map[string][]string{
		folder + ".yaml":                                 {"PackageVersion: 2.0.59", "ManifestType: version"},
		folder + ".installer.yaml":                       {"InstallerSha256: AAAA", "InstallerSha256: BBBB", "/download/2.0.59/switch-library-manager-web-windows-x64.zip", "ReleaseDate: 2026-12-28"},
		folder + ".locale.en-US.yaml":                    {"/tag/2.0.59", "License: AGPL-3.0"},
		"homebrew/Formula/switch-library-manager-web.rb": {`version "2.0.59"`, `sha256 "cccc`, `sha256 "dddd`, `sha256 "eeee`, `sha256 "ffff`},
	} {
		for _, text := range want {
			if !strings.Contains(files[path], text) {
				t.Errorf("%s has no %q:\n%s", path, text, files[path])
			}
		}
	}
	if len(files) != 4 {
		t.Errorf("%d files", len(files))
	}
}

// No files for a version without a good signature, not published, or without one of the files.
func TestPackagesRefused(t *testing.T) {
	published := `{"published_at":"2026-12-28T10:00:00Z"}`
	get, keys := release(t, sums, published)
	_, others := release(t, sums, published)
	draft, draftKeys := release(t, sums, `{"published_at":null}`)
	short, shortKeys := release(t, strings.SplitAfter(sums, "\n")[0], published)
	for name, c := range map[string]struct {
		version string
		get     func(string) ([]byte, error)
		keys    []selfupdate.PublicKey
	}{
		"another key":    {"2.0.59", get, others},
		"a draft":        {"2.0.59", draft, draftKeys},
		"without a file": {"2.0.59", short, shortKeys},
		"no version":     {"latest", get, keys},
		"not there":      {"2.0.60", get, keys},
	} {
		if files, err := packagesOf(c.version, c.get, c.keys); err == nil {
			t.Errorf("%s: %d files", name, len(files))
		}
	}
}
