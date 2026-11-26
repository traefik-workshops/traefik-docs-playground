package main

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// image is a container image the playground preloads, so the default
// examples need no registry: pulls go through the browser's network relay,
// which is slow, and share its address with every other user.
type image struct {
	ref string
	// digest pins the index or manifest the tag pointed to.
	digest string
}

var (
	traefikImage = image{ref: "docker.io/library/traefik:v3.7.20", digest: "sha256:8301d6f60957a422f98918aacf2b01482abde3e74ead3719aabdb7c64045fe28"}
	whoamiImage  = image{ref: "docker.io/traefik/whoami:v1.11.0", digest: "sha256:200689790a0a0ea48ca45992e0450bc26ccab5307375b41c84dfc4f2475937ab"}
	pauseImage   = image{ref: "registry.k8s.io/pause:3.10.1", digest: "sha256:278fb9dbcca9518083ad1e11276933a2e96f23de604a3a08cc3c80002767d24c"}
)

var modeImages = map[string][]image{
	"docker":     {traefikImage, whoamiImage},
	"kubernetes": {traefikImage, whoamiImage, pauseImage},
}

const platformArch = "arm64"

// imageFile is one entry of images.json; it has the fields the page's
// download cache uses for store paths.
type imageFile struct {
	Ref        string `json:"ref"`
	Basename   string `json:"basename"`
	URL        string `json:"url"`
	FileSHA256 string `json:"fileSha256"`
	FileSize   int64  `json:"fileSize"`
}

type descriptor struct {
	MediaType   string            `json:"mediaType"`
	Digest      string            `json:"digest"`
	Size        int64             `json:"size"`
	Platform    *platform         `json:"platform,omitempty"`
	Annotations map[string]string `json:"annotations,omitempty"`
}

type platform struct {
	Architecture string `json:"architecture"`
	OS           string `json:"os"`
}

type manifest struct {
	MediaType string       `json:"mediaType"`
	Manifests []descriptor `json:"manifests"`
	Config    descriptor   `json:"config"`
	Layers    []descriptor `json:"layers"`
}

// buildImages writes an OCI archive of each image under dest and returns
// the archives of each mode.
func buildImages(cache, dest string) (map[string][]imageFile, error) {
	reg := &registry{cache: filepath.Join(cache, "blobs"), tokens: map[string]string{}}
	built := map[string]imageFile{}
	out := map[string][]imageFile{}
	for mode, imgs := range modeImages {
		for _, img := range imgs {
			f, ok := built[img.ref]
			if !ok {
				data, err := reg.archive(img)
				if err != nil {
					return nil, fmt.Errorf("%s: %w", img.ref, err)
				}
				sum := sha256.Sum256(data)
				name := strings.NewReplacer("/", "_", ":", "_").Replace(img.ref[strings.Index(img.ref, "/")+1:])
				f = imageFile{
					Ref:        img.ref,
					Basename:   fmt.Sprintf("%s-%s.tar", name, hex.EncodeToString(sum[:4])),
					FileSHA256: hex.EncodeToString(sum[:]),
					FileSize:   int64(len(data)),
				}
				f.URL = "gen/images/" + f.Basename
				if err := writeFile(filepath.Join(dest, f.Basename), data); err != nil {
					return nil, err
				}
				fmt.Fprintf(os.Stderr, "image %s: %.1f MB\n", img.ref, float64(len(data))/1e6)
				built[img.ref] = f
			}
			out[mode] = append(out[mode], f)
		}
	}
	return out, nil
}

type registry struct {
	cache  string
	tokens map[string]string
}

// archive returns an OCI image layout tar of the image's linux/arm64
// manifest, named for containerd (ctr import, docker load) and with a
// Docker manifest.json for docker load without the containerd store.
func (r *registry) archive(img image) ([]byte, error) {
	host, repo, tag, err := parseRef(img.ref)
	if err != nil {
		return nil, err
	}
	ref := img.digest
	if ref == "" {
		ref = tag
	}
	body, mediaType, err := r.manifest(host, repo, ref, img.digest)
	if err != nil {
		return nil, err
	}
	var m manifest
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, err
	}
	if len(m.Manifests) > 0 {
		var chosen *descriptor
		for i, d := range m.Manifests {
			if d.Platform != nil && d.Platform.OS == "linux" && d.Platform.Architecture == platformArch {
				chosen = &m.Manifests[i]
				break
			}
		}
		if chosen == nil {
			return nil, fmt.Errorf("no linux/%s manifest", platformArch)
		}
		if body, mediaType, err = r.manifest(host, repo, chosen.Digest, chosen.Digest); err != nil {
			return nil, err
		}
		m = manifest{}
		if err := json.Unmarshal(body, &m); err != nil {
			return nil, err
		}
	}
	if m.Config.Digest == "" || len(m.Layers) == 0 {
		return nil, errors.New("unexpected manifest")
	}

	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	add := func(name string, data []byte) error {
		hdr := &tar.Header{Name: name, Mode: 0o644, Size: int64(len(data)), ModTime: time.Unix(0, 0), Format: tar.FormatPAX}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		_, err := tw.Write(data)
		return err
	}
	blobPath := func(digest string) string { return "blobs/" + strings.Replace(digest, ":", "/", 1) }

	manifestDigest := digestOf(body)
	var layerPaths []string
	for _, d := range append([]descriptor{m.Config}, m.Layers...) {
		data, err := r.blob(host, repo, d.Digest)
		if err != nil {
			return nil, err
		}
		if err := add(blobPath(d.Digest), data); err != nil {
			return nil, err
		}
		if d.Digest != m.Config.Digest {
			layerPaths = append(layerPaths, blobPath(d.Digest))
		}
	}
	if err := add(blobPath(manifestDigest), body); err != nil {
		return nil, err
	}

	index, _ := json.Marshal(map[string]any{
		"schemaVersion": 2,
		"mediaType":     "application/vnd.oci.image.index.v1+json",
		"manifests": []descriptor{{
			MediaType: mediaType,
			Digest:    manifestDigest,
			Size:      int64(len(body)),
			Platform:  &platform{Architecture: platformArch, OS: "linux"},
			Annotations: map[string]string{
				"io.containerd.image.name":          img.ref,
				"org.opencontainers.image.ref.name": tag,
			},
		}},
	})
	dockerManifest, _ := json.Marshal([]map[string]any{{
		"Config":   blobPath(m.Config.Digest),
		"RepoTags": []string{dockerTag(img.ref)},
		"Layers":   layerPaths,
	}})
	for name, data := range map[string][]byte{
		"oci-layout":    []byte(`{"imageLayoutVersion":"1.0.0"}`),
		"index.json":    index,
		"manifest.json": dockerManifest,
	} {
		if err := add(name, data); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

var refPattern = regexp.MustCompile(`^([^/]+)/(.+):([^:/]+)$`)

func parseRef(ref string) (host, repo, tag string, err error) {
	m := refPattern.FindStringSubmatch(ref)
	if m == nil {
		return "", "", "", fmt.Errorf("unsupported image reference %q", ref)
	}
	host = m[1]
	if host == "docker.io" {
		host = "registry-1.docker.io"
	}
	return host, m[2], m[3], nil
}

// dockerTag is the short name Docker shows for ref.
func dockerTag(ref string) string {
	ref = strings.TrimPrefix(ref, "docker.io/")
	return strings.TrimPrefix(ref, "library/")
}

func digestOf(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

const manifestTypes = "application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, " +
	"application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.v2+json"

func (r *registry) manifest(host, repo, ref, want string) ([]byte, string, error) {
	body, mediaType, err := r.get(host, repo, "manifests/"+ref, manifestTypes)
	if err != nil {
		return nil, "", err
	}
	if want != "" && digestOf(body) != want {
		return nil, "", fmt.Errorf("manifest %s: digest mismatch", ref)
	}
	if want == "" {
		fmt.Fprintf(os.Stderr, "%s/%s:%s is %s; pin it\n", host, repo, ref, digestOf(body))
	}
	return body, mediaType, nil
}

func (r *registry) blob(host, repo, digest string) ([]byte, error) {
	cached := filepath.Join(r.cache, strings.Replace(digest, ":", "-", 1))
	if data, err := os.ReadFile(cached); err == nil && digestOf(data) == digest {
		return data, nil
	}
	data, _, err := r.get(host, repo, "blobs/"+digest, "")
	if err != nil {
		return nil, err
	}
	if digestOf(data) != digest {
		return nil, fmt.Errorf("blob %s: digest mismatch", digest)
	}
	return data, writeFile(cached, data)
}

var challenge = regexp.MustCompile(`(\w+)="([^"]*)"`)

func (r *registry) get(host, repo, path, accept string) ([]byte, string, error) {
	url := fmt.Sprintf("https://%s/v2/%s/%s", host, repo, path)
	for attempt := 0; attempt < 2; attempt++ {
		req, err := http.NewRequest(http.MethodGet, url, nil)
		if err != nil {
			return nil, "", err
		}
		if accept != "" {
			req.Header.Set("Accept", accept)
		}
		if tok := r.tokens[host+"/"+repo]; tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return nil, "", err
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			return nil, "", err
		}
		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
			if err := r.authenticate(host, repo, resp.Header.Get("Www-Authenticate")); err != nil {
				return nil, "", err
			}
			continue
		}
		if resp.StatusCode != http.StatusOK {
			return nil, "", fmt.Errorf("GET %s: %s", url, resp.Status)
		}
		return body, resp.Header.Get("Content-Type"), nil
	}
	return nil, "", fmt.Errorf("GET %s: unauthorized", url)
}

func (r *registry) authenticate(host, repo, header string) error {
	params := map[string]string{}
	for _, m := range challenge.FindAllStringSubmatch(header, -1) {
		params[m[1]] = m[2]
	}
	if params["realm"] == "" {
		return fmt.Errorf("unsupported auth challenge %q", header)
	}
	url := fmt.Sprintf("%s?service=%s&scope=repository:%s:pull", params["realm"], params["service"], repo)
	resp, err := http.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var tok struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&tok); err != nil {
		return err
	}
	r.tokens[host+"/"+repo] = orDefault(tok.Token, tok.AccessToken)
	return nil
}
