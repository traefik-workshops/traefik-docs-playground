package main

import (
	"bufio"
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"strconv"
	"strings"

	"github.com/traefik-workshops/traefik-docs-playground/internal/fetch"
)

const binaryCache = "https://cache.nixos.org"

// root is a store path the guest runs programs from.
type root struct {
	basename string
	// only, when set, lists the files to unpack from the path; the rest of
	// it is downloaded but never written into the guest's store.
	only []string
	// bin is the directory that goes on the guest's PATH ("bin" when empty).
	bin string
}

type mode struct {
	roots []root
	// exclude lists store path names (without the hash) left out of the
	// closure: dependencies of the roots that the playground never runs.
	exclude []string
}

// The aarch64-linux builds the unkernel guest runs, as cache.nixos.org has them.
var (
	traefik    = root{basename: "nrqmxambnnhg304awf8rfykpbyn49w7a-traefik-3.7.16"}
	whoami     = root{basename: "8yz3ja38bkpjwc78bjnxgqf3f77dqax7-whoami-1.12.0"}
	curl       = root{basename: "ff0l1whvka07jcyc7sdgjlcp9q0nza10-curl-8.23.0-bin"}
	containerd = root{
		basename: "k6idbh9g0v7m7vvc649yy8vlj6lb8h6q-containerd-2.4.1",
		only:     []string{"bin/containerd", "bin/containerd-shim-runc-v2"},
	}
	// ctr imports the preloaded images into the kubelet's containerd.
	containerdWithCtr = root{
		basename: containerd.basename,
		only:     append([]string{"bin/ctr"}, containerd.only...),
	}
	// crun loads libkrun only for its microVM handler; both modes exclude it.
	crun = root{basename: "7d1kvfx3mpr8j37qi7nidvpcdcpcsl97-crun-1.31"}
)

var modes = map[string]mode{
	"file": {roots: []root{traefik, whoami, curl}},
	"docker": {
		roots: []root{
			{
				basename: "gij0ly9r3ncqmikxvck0qmpdigk92xbz-moby-29.9.3",
				only:     []string{"libexec/docker/dockerd"},
				bin:      "libexec/docker",
			},
			{
				basename: "jlgylba7kczv5c8xzb36w85mywr1hvrl-docker-29.9.3",
				only:     []string{"libexec/docker/docker"},
				bin:      "libexec/docker",
			},
			{basename: "xs4r242lk5kgw0w46zwislr8l52q0ilg-docker-compose-5.7.1"},
			containerd,
			crun,
			{basename: "3xcs5is9f739fdcrazrki4rmq885b2ja-iproute2-7.2.0", only: []string{"bin/ip"}},
			curl,
		},
		// dockerd's wrapper pulls in rootless mode, filesystem tools, its own
		// runc and containerd, and buildx; dockerd runs here with crun and the
		// containerd above.
		exclude: []string{
			"docker-buildx-", "docker-containerd-", "docker-runc-", "docker-tini-",
			"rootlesskit-", "slirp4netns-", "fuse-overlayfs-", "git-minimal-",
			"xfsprogs-", "e2fsprogs-", "python3-", "python3.",
			"libkrun-", "libkrunfw-",
		},
	},
	"kubernetes": {
		roots: []root{
			{
				// One store path with every Kubernetes binary (372 MB unpacked).
				basename: "cqmaggvr2k52j1yqfw0vi4g8q37l40s0-kubernetes-1.37.2",
				only: []string{
					"bin/kube-apiserver", "bin/kube-controller-manager",
					"bin/kube-scheduler", "bin/kubelet",
				},
			},
			{basename: "a98laxsk3b50llhr58ba22bmv19asg2j-kubectl-1.37.2"},
			{basename: "rznv34zfhiyfz6fxjqgm3xksahbihgvm-etcd-3.7.4"},
			{basename: "jsc4d154qyhhmbqzlk8fbdqrf42pwasn-kubernetes-helm-4.3.2"},
			containerdWithCtr,
			crun,
			{
				basename: "0s0yd28if7vsp9v5qdskj4lnggixzs5j-cni-plugins-1.10.0",
				only:     []string{"bin/ptp", "bin/host-local", "bin/loopback"},
			},
			curl,
		},
		exclude: []string{"libkrun-", "libkrunfw-"},
	},
}

// storePath is one entry of a closure file, what the page needs to download
// and unpack a store path.
type storePath struct {
	Basename    string   `json:"basename"`
	URL         string   `json:"url"`
	Compression string   `json:"compression"`
	FileSHA256  string   `json:"fileSha256"`
	FileSize    int64    `json:"fileSize"`
	NarSize     int64    `json:"narSize"`
	Only        []string `json:"only,omitempty"`
}

type closure struct {
	// Bin lists the directories, relative to /nix/store, on the guest's PATH.
	Bin   []string    `json:"bin"`
	Paths []storePath `json:"paths"`
}

func resolveClosure(cache string, m mode) (closure, error) {
	only := map[string][]string{}
	c := closure{}
	queue := make([]string, 0, len(m.roots))
	for _, r := range m.roots {
		c.Bin = append(c.Bin, path.Join(r.basename, orDefault(r.bin, "bin")))
		only[r.basename] = r.only
		queue = append(queue, r.basename)
	}

	seen := map[string]bool{}
	for len(queue) > 0 {
		basename := queue[0]
		queue = queue[1:]
		if seen[basename] || excluded(m.exclude, basename) {
			continue
		}
		seen[basename] = true

		info, err := fetchNarinfo(cache, basename[:32])
		if err != nil {
			return closure{}, fmt.Errorf("%s: %w", basename, err)
		}
		if info.Compression != "zstd" && info.Compression != "none" {
			return closure{}, fmt.Errorf("%s: compression %q is not supported by the page", basename, info.Compression)
		}
		info.Basename = basename
		info.Only = only[basename]
		c.Paths = append(c.Paths, info.storePath)
		queue = append(queue, info.references...)
	}
	return c, nil
}

func excluded(exclude []string, basename string) bool {
	name := basename[33:]
	for _, prefix := range exclude {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

type narinfo struct {
	storePath
	references []string
}

func fetchNarinfo(cache, digest string) (narinfo, error) {
	data, err := fetch.Cached(cache, binaryCache+"/"+digest+".narinfo")
	if err != nil {
		return narinfo{}, err
	}

	var info narinfo
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		key, value, ok := strings.Cut(sc.Text(), ": ")
		if !ok {
			continue
		}
		switch key {
		case "URL":
			info.URL = binaryCache + "/" + value
		case "Compression":
			info.Compression = value
		case "FileHash":
			sum, err := nixSHA256(value)
			if err != nil {
				return narinfo{}, err
			}
			info.FileSHA256 = sum
		case "FileSize":
			if info.FileSize, err = strconv.ParseInt(value, 10, 64); err != nil {
				return narinfo{}, err
			}
		case "NarSize":
			if info.NarSize, err = strconv.ParseInt(value, 10, 64); err != nil {
				return narinfo{}, err
			}
		case "References":
			info.references = strings.Fields(value)
		}
	}
	if info.URL == "" || info.FileSHA256 == "" {
		return narinfo{}, errors.New("incomplete narinfo")
	}
	return info, sc.Err()
}

const nixBase32Alphabet = "0123456789abcdfghijklmnpqrsvwxyz"

// nixSHA256 turns a narinfo hash ("sha256:<nix base32>") into hex.
func nixSHA256(field string) (string, error) {
	s, ok := strings.CutPrefix(field, "sha256:")
	if !ok || len(s) != 52 {
		return "", fmt.Errorf("unsupported hash %q", field)
	}
	out := make([]byte, 32)
	for n := 0; n < len(s); n++ {
		digit := strings.IndexByte(nixBase32Alphabet, s[len(s)-n-1])
		if digit < 0 {
			return "", fmt.Errorf("invalid nix base32 %q", s)
		}
		b := n * 5
		i, j := b/8, uint(b%8)
		out[i] |= byte(digit << j)
		if i+1 < len(out) {
			out[i+1] |= byte(digit >> (8 - j))
		}
	}
	return hex.EncodeToString(out), nil
}

func orDefault(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}
