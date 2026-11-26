package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha512"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"path"
	"path/filepath"
	"strings"

	"github.com/traefik-workshops/traefik-docs-playground/internal/fetch"
)

type npmPackage struct {
	name      string
	tarball   string
	integrity string
	// files maps a path in the package (after "package/") to its path under
	// web/gen/vendor; a path ending in "/" copies the directory.
	files map[string]string
}

var npmPackages = []npmPackage{
	{
		name:      "unkernel",
		tarball:   "https://registry.npmjs.org/unkernel/-/unkernel-0.2.0-261124-75694e2.tgz",
		integrity: "sha512-BcrESfsa1X9vMPbZQek1oeUHQisVeNzcxxCF3NIHbxVqIWkQRYB4RUUJUUGq39rf3627ek16JhAgyd9wDsnK4A==",
		files: map[string]string{
			"dist/web.mjs":       "unkernel/web.mjs",
			"dist/unkernel.wasm": "unkernel/unkernel.wasm",
			"dist/_chunks/":      "unkernel/_chunks/",
			"LICENSE-MIT":        "unkernel/LICENSE-MIT",
		},
	},
	{
		name:      "monaco-editor",
		tarball:   "https://registry.npmjs.org/monaco-editor/-/monaco-editor-0.52.2.tgz",
		integrity: "sha512-GEQWEZmfkOGLdd3XK8ryrfWz3AIP8YymVXiPHEdewrUq7mh0qrKrfHLNCXcbB6sTnMLnOZ3ztSiKcciFUkIJwQ==",
		files: map[string]string{
			"min/vs/": "monaco/vs/",
			"LICENSE": "monaco/LICENSE",
		},
	},
	{
		name:      "@xterm/xterm",
		tarball:   "https://registry.npmjs.org/@xterm/xterm/-/xterm-5.5.0.tgz",
		integrity: "sha512-hqJHYaQb5OptNunnyAnkHyM8aCjZ1MEIDTQu1iIbbTD/xops91NB5yq1ZK/dC2JDbVWtF23zUtl9JE2NqwT87A==",
		files: map[string]string{
			"lib/xterm.js":  "xterm/xterm.js",
			"css/xterm.css": "xterm/xterm.css",
			"LICENSE":       "xterm/LICENSE",
		},
	},
	{
		name:      "@xterm/addon-fit",
		tarball:   "https://registry.npmjs.org/@xterm/addon-fit/-/addon-fit-0.10.0.tgz",
		integrity: "sha512-UFYkDm4HUahf2lnEyHvio51TNGiLK66mqP2JoATy7hRZeXaGMRDr00JiSF7m63vR5WKATF605yEggJKsw0JpMQ==",
		files: map[string]string{
			"lib/addon-fit.js": "xterm/addon-fit.js",
		},
	},
	{
		name:      "fzstd",
		tarball:   "https://registry.npmjs.org/fzstd/-/fzstd-0.1.1.tgz",
		integrity: "sha512-dkuVSOKKwh3eas5VkJy1AW1vFpet8TA/fGmVA5krThl8YcOVE/8ZIoEA1+U1vEn5ckxxhLirSdY837azmbaNHA==",
		files: map[string]string{
			"esm/index.mjs": "fzstd/index.mjs",
			"LICENSE":       "fzstd/LICENSE",
		},
	},
}

func vendor(cache, dest string, pkg npmPackage) error {
	data, err := fetch.Cached(cache, pkg.tarball)
	if err != nil {
		return err
	}
	sum := sha512.Sum512(data)
	if got := "sha512-" + base64.StdEncoding.EncodeToString(sum[:]); got != pkg.integrity {
		return fmt.Errorf("integrity mismatch: got %s", got)
	}

	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return err
	}
	tr := tar.NewReader(gz)
	copied := map[string]bool{}
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		name := strings.TrimPrefix(path.Clean(hdr.Name), "package/")
		target, src := destination(pkg.files, name)
		if target == "" {
			continue
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			return err
		}
		if err := writeFile(filepath.Join(dest, filepath.FromSlash(target)), body); err != nil {
			return err
		}
		copied[src] = true
	}

	for src := range pkg.files {
		if !copied[src] {
			return fmt.Errorf("%s not found in the package", src)
		}
	}
	return nil
}

// destination returns where name goes under the vendor directory, and which
// entry of files matched it.
func destination(files map[string]string, name string) (string, string) {
	for src, dst := range files {
		if strings.HasSuffix(src, "/") {
			if rest, ok := strings.CutPrefix(name, src); ok {
				return dst + rest, src
			}
			continue
		}
		if name == src {
			return dst, src
		}
	}
	return "", ""
}
