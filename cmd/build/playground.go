package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"io/fs"
	"math/big"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/traefik-workshops/traefik-docs-playground/internal/fetch"
)

const (
	chartURL    = "https://traefik.github.io/charts/traefik/traefik-42.4.3.tgz"
	chartSHA256 = "894ea5b9c52315d1515b12787c2535d035f12cffdf702899f2d95bd1efd4b9ae"

	// Mozilla's CA bundle as curl.se publishes it, for image pulls over TLS.
	caBundleURL    = "https://curl.se/ca/cacert-2026-10-20.pem"
	caBundleSHA256 = "796f1389bfea13c0ed78f663b765baaff54a508e5483786bd6ece73c5e3e3cbe"
)

// buildPlayground writes the guest's files under dest, one directory per
// mode, and files.json, which lists them by mode for the page.
func buildPlayground(root, cache, dest string, modeNames []string) error {
	src := filepath.Join(root, "playground")
	if err := copyFile(filepath.Join(src, "lib.sh"), filepath.Join(dest, "lib.sh")); err != nil {
		return err
	}
	for _, m := range modeNames {
		if err := copyDir(filepath.Join(src, m), filepath.Join(dest, m)); err != nil {
			return err
		}
	}

	pgnet := exec.Command("go", "build", "-trimpath", "-ldflags=-s -w", "-o", filepath.Join(dest, "docker", "pgnet"), "./cmd/pgnet")
	pgnet.Dir = root
	pgnet.Env = append(os.Environ(), "GOOS=linux", "GOARCH=arm64", "CGO_ENABLED=0")
	pgnet.Stderr = os.Stderr
	if err := pgnet.Run(); err != nil {
		return fmt.Errorf("building pgnet: %w", err)
	}

	for name, pinned := range map[string][2]string{
		"kubernetes/traefik-chart.tgz": {chartURL, chartSHA256},
		"ca-certificates.crt":          {caBundleURL, caBundleSHA256},
	} {
		data, err := fetchPinned(cache, pinned[0], pinned[1])
		if err != nil {
			return err
		}
		if err := writeFile(filepath.Join(dest, filepath.FromSlash(name)), data); err != nil {
			return err
		}
	}
	if err := writePKI(filepath.Join(dest, "kubernetes", "pki")); err != nil {
		return err
	}

	index := map[string][]string{}
	for _, m := range modeNames {
		files := []string{"lib.sh", "ca-certificates.crt"}
		err := filepath.WalkDir(filepath.Join(dest, m), func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			rel, err := filepath.Rel(dest, p)
			files = append(files, filepath.ToSlash(rel))
			return err
		})
		if err != nil {
			return err
		}
		index[m] = files
	}
	return writeJSON(filepath.Join(dest, "files.json"), index)
}

func fetchPinned(cache, url, sha string) ([]byte, error) {
	data, err := fetch.Cached(cache, url)
	if err != nil {
		return nil, err
	}
	if sum := sha256.Sum256(data); hex.EncodeToString(sum[:]) != sha {
		return nil, fmt.Errorf("%s: unexpected sha256", url)
	}
	return data, nil
}

// writePKI writes a throwaway CA, the API server's certificate and the
// service account key pair. They only ever protect a cluster inside a
// browser tab, so they are generated at build time and published.
func writePKI(dir string) error {
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	now := time.Now()
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "playground-ca"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.AddDate(10, 0, 0),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		return err
	}

	apiKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	apiTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "kube-apiserver"},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.AddDate(10, 0, 0),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames: []string{
			"localhost", "kubernetes", "kubernetes.default",
			"kubernetes.default.svc", "kubernetes.default.svc.cluster.local",
		},
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1), net.IPv4(10, 43, 0, 1), net.IPv4(10, 42, 255, 1)},
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		return err
	}
	apiDER, err := x509.CreateCertificate(rand.Reader, apiTmpl, caCert, &apiKey.PublicKey, caKey)
	if err != nil {
		return err
	}

	saKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	saPub, err := x509.MarshalPKIXPublicKey(&saKey.PublicKey)
	if err != nil {
		return err
	}

	files := map[string][]byte{
		"ca.crt":        pemBlock("CERTIFICATE", caDER),
		"apiserver.crt": pemBlock("CERTIFICATE", apiDER),
		"sa.pub":        pemBlock("PUBLIC KEY", saPub),
	}
	for name, key := range map[string]*ecdsa.PrivateKey{"apiserver.key": apiKey, "sa.key": saKey} {
		der, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			return err
		}
		files[name] = pemBlock("PRIVATE KEY", der)
	}
	for name, data := range files {
		if err := writeFile(filepath.Join(dir, name), data); err != nil {
			return err
		}
	}
	return nil
}

func pemBlock(kind string, der []byte) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der})
}

func copyDir(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if strings.HasPrefix(d.Name(), ".") && p != src {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		return copyFile(p, filepath.Join(dst, rel))
	})
}

func copyFile(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return writeFile(dst, data)
}

type example struct {
	Files map[string]string `json:"files"`
	Try   string            `json:"try"`
}

// readExamples returns the examples of each mode. A mode's _base directory
// holds files every one of its examples starts from.
func readExamples(dir string, modeNames []string) (map[string]map[string]example, error) {
	all := map[string]map[string]example{}
	for _, m := range modeNames {
		base, err := readExample(filepath.Join(dir, m, "_base"))
		if err != nil && !os.IsNotExist(err) {
			return nil, err
		}
		entries, err := os.ReadDir(filepath.Join(dir, m))
		if err != nil {
			return nil, err
		}
		examples := map[string]example{}
		for _, e := range entries {
			if !e.IsDir() || strings.HasPrefix(e.Name(), ".") || strings.HasPrefix(e.Name(), "_") {
				continue
			}
			ex, err := readExample(filepath.Join(dir, m, e.Name()))
			if err != nil {
				return nil, err
			}
			for name, content := range base.Files {
				if _, ok := ex.Files[name]; !ok {
					ex.Files[name] = content
				}
			}
			examples[e.Name()] = ex
		}
		if len(examples) == 0 {
			return nil, fmt.Errorf("mode %s has no example", m)
		}
		all[m] = examples
	}
	return all, nil
}

func readExample(dir string) (example, error) {
	files, err := os.ReadDir(dir)
	if err != nil {
		return example{}, err
	}
	ex := example{Files: map[string]string{}}
	names := make([]string, 0, len(files))
	for _, f := range files {
		if !f.IsDir() {
			names = append(names, f.Name())
		}
	}
	sort.Strings(names)
	for _, name := range names {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return example{}, err
		}
		if name == "try.sh" {
			ex.Try = string(data)
			continue
		}
		ex.Files[name] = string(data)
	}
	return ex, nil
}
