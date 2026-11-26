# Traefik docs playground

An experiment: a "Try it in your browser" page for the Traefik documentation. The page boots a
Linux VM in the browser tab, on the engine [trynix.dev](https://trynix.dev) uses
([unkernel](https://www.npmjs.com/package/unkernel), Linux compiled to WebAssembly). The VM
runs Traefik with one of three providers: File, Docker or Kubernetes. The reader edits the
Traefik configuration and the workloads, applies them, sends requests with `curl` and reads
the Traefik logs. No server runs anywhere: the packages come from cache.nixos.org, and the
page and its files come from any static host.

## The playground page

```
┌ Traefik Playground  Provider [Kubernetes ▾]  Example [weighted-round-robin ▾]  [Share] [Delete] [▶ Apply] ┐
│ EXPLORER          │ values.yaml                         │ TRAEFIK LOGS                          │
│ ⌄ TRAEFIK         │ (Monaco, VS Code's editor)          │ kubectl logs -f deployment/traefik    │
│  ≡ values.yaml    │                                     │                                       │
│ ⌄ WORKSPACE       ├─────────────────────────────────────┤                                       │
│  ≡ whoami.yaml    │ TERMINAL │ OUTPUT                   │                                       │
│  ≡ …              │ /workspace # curl -H 'Host: …' …    │                                       │
└ Kubernetes playground ready in 58 s · 4 CPUs                     All 302 MB from the browser cache ┘
```

- **Provider.** File, Docker or Kubernetes. Each one boots its own guest, so a switch reloads
  the page (`?mode=file|docker|kubernetes`).
- **Traefik configuration.** The explorer pins it under TRAEFIK:

  | Provider   | Traefik configuration                       | Apply                                                                                   |
  | ---------- | ------------------------------------------- | --------------------------------------------------------------------------------------- |
  | File       | `traefik.yml`, the static configuration     | Copies the workspace to `/etc/traefik`. Restarts Traefik if `traefik.yml` changed; the file provider reloads the other files. |
  | Docker     | `compose.yml`, with the `traefik` service   | `docker compose up --detach --remove-orphans`                                           |
  | Kubernetes | `values.yaml`, the Helm values of the chart | `helm upgrade --install` if `values.yaml` changed, then `kubectl apply` on the other files. Delete runs `kubectl delete` on them. |

- **Workloads.** whoami backends: processes on `:8081`–`:8083` (File), compose services
  (Docker), Deployments and Services (Kubernetes).
- **Share.** Puts the provider and every workspace file in the link's fragment
  (`#w=` + base64url of deflate-raw JSON). No server stores it. The fragment of each example
  is 0.4–0.8 KB. Opening the link boots the same provider with those files.
- **Editor.** The workspace is a `MemoryFs` that the guest mounts read-write at `/workspace`.
  A change made in the guest (`vi`, `kubectl get -o yaml > x.yaml`) shows up in the editor.
  Ctrl/Cmd+S applies.
- **Terminal.** Starts with the guest, so the reader can watch the setup. `kubectl`, `helm`,
  `docker` and `curl` are configured for the provider.
- **No second download.** The page downloads each store path's NAR and each image, checks its
  hash, and keeps it in the Cache API. A refresh reads everything from there. The guest's
  state is lost on refresh, by design.

Measured on 2026-11-26 in the Claude app's built-in Chromium, with the pane hidden (so the
guest was throttled):

| Provider   | Download, first visit             | Ready (from the cache) | Guest memory          |
| ---------- | --------------------------------- | ---------------------- | --------------------- |
| File       | 60 MB                             | 5–7 s                  | 2 GiB                 |
| Docker     | 118 MB + 53 MB of images          | 14–20 s                | 2 GiB                 |
| Kubernetes | 249 MB + 53 MB of images          | 58 s                   | 3 GiB, 595 MB used    |

## What runs in the guest

The guest kernel has cgroup v2 with only the `pids` controller, and no BPF, netfilter, bridge,
macvlan, vxlan, tun or `CONFIG_KEYS`. Each provider works around that with configuration and
one small program, [`cmd/pgnet`](cmd/pgnet):

- **Container runtime.** runc needs a BPF device cgroup, so containers run with
  `crun --cgroup-manager=disabled`. dockerd and containerd use it as their runtime. dockerd's
  BuildKit also wants a `runc` binary, which is a link to crun.
- **Docker networking.** Docker's bridge driver needs the kernel's bridge. `pgnet` is a Docker
  network driver that works like the CNI `ptp` plugin: a veth pair per container, a `/32` route
  on the host, and proxy ARP so containers reach each other through the host. Published ports
  go through a TCP proxy in `pgnet`, as remote drivers handle port mappings themselves. A
  compose override (`playground/docker/compose.playground.yml`) puts the project's default
  network on `pgnet`.
- **Docker API.** dockerd fills `NetworkSettings.Ports` only for its built-in drivers
  (`getEndpointPortMapInfo` in moby's `daemon/network.go` type-asserts the driver's data). The
  Traefik Docker provider reads the backend port there. So `pgnet` also serves
  `/var/run/docker.sock` in front of dockerd, and adds the exposed and published ports to
  container inspect responses.
- **Kubernetes.** Stock etcd, kube-apiserver, controller manager, scheduler, kubelet and
  containerd. k3s refuses to start (`failed to find cpu cgroup (v2)`). The kubelet runs with
  `cgroupsPerQOS: false`, no node allocatable enforcement and no eviction. It checks
  `kernel/keys/*` sysctls the kernel does not have, so it reads a copy of `/proc/sys/kernel`
  that adds them. Pods get their network from the CNI `ptp` plugin.
- **No kube-proxy.** The `kubernetes` Service IP (10.43.0.1) is a local address and the API
  server listens on `:443`, so pods reach the API server without kube-proxy. Traefik runs on
  the host network (`playground/kubernetes/values-playground.yaml`, applied before the
  workspace's values) and sends traffic to pod IPs from the EndpointSlices. Other ClusterIPs
  do not route.
- **Preloaded images.** The guest's network goes through a Wisp relay (`wss://wisp.pi0.io`).
  A 45 MB image pull through it took minutes and timed out. All users also share the relay's
  address, so Docker Hub's anonymous rate limit would apply to all of them together. So
  [`cmd/build`](cmd/build/images.go) fetches `traefik:v3.7.20`, `traefik/whoami:v1.11.0` and
  `registry.k8s.io/pause:3.10.1` (linux/arm64, pinned by digest) and writes OCI archives. The
  guest loads them with `docker load` or `ctr images import`. Other images are pulled through
  the relay.
- **Small gaps.** The guest has no `/etc/hosts` (containerd copies it into each pod) and no CA
  bundle (image pulls). `playground/lib.sh` adds both. The bundle is Mozilla's, from curl.se,
  pinned by hash.
- **Throwaway PKI.** `cmd/build` generates the cluster's CA, the API server certificate and the
  service account key. They are published with the page, which is acceptable because the
  cluster lives in a browser tab.

## Run it

Chrome (the engine needs JSPI):

```bash
go run ./cmd/build
```

```bash
go run ./cmd/serve -dir web
```

Then open http://127.0.0.1:8765/?mode=kubernetes&example=weighted-round-robin. `cmd/serve`
sends the COOP/COEP headers the guest's CPU workers need.

`cmd/build` reads cache.nixos.org, registry.npmjs.org, traefik.github.io, curl.se, Docker Hub
and registry.k8s.io, and keeps what it downloads in `.cache/`.

A push to `main` deploys the page to https://traefik-workshops.github.io/traefik-docs-playground/
([`.github/workflows/pages.yml`](.github/workflows/pages.yml) runs `cmd/build` and publishes
`web/`). GitHub Pages cannot send the COOP/COEP headers, so [`web/coi.js`](web/coi.js) is a
service worker that adds them. The first visit reloads the page once, when the service worker
takes control.

## Layout

- [`web/`](web): the page. [`app.js`](web/app.js) (UI and guest), [`nix.js`](web/nix.js)
  (NAR download, cache and unpack), [`share.js`](web/share.js) (share links),
  [`coi.js`](web/coi.js) (cross-origin isolation on static hosts).
- [`playground/`](playground): what runs in the guest. `lib.sh`, then one directory per
  provider with `up.sh` (boot), `apply.sh` (the Apply button), `logs.sh` (the logs pane) and
  `profile.sh` (terminal environment).
- [`playground/examples/<provider>/<name>/`](playground/examples): the workspace of each
  example, and a `try.sh` with the commands the terminal suggests. Files in
  `examples/kubernetes/_base/` (Helm values, whoami Deployments) go into every Kubernetes
  example.
- [`cmd/build`](cmd/build): fills `web/gen/` with the vendored libraries (pinned by npm
  integrity), one Nix closure per provider (`closure-<provider>.json`), the images, the
  playground files, the PKI and the Traefik chart (pinned by hash).
- [`cmd/pgnet`](cmd/pgnet): the Docker network driver and Docker API proxy (linux/arm64,
  built by `cmd/build`).
- [`cmd/serve`](cmd/serve/main.go): a static server with the COOP/COEP headers.

To add an example, create `playground/examples/<provider>/<name>/` with its files and a
`try.sh`, then run `cmd/build` again.

## Limits and next steps

- **Kubernetes.** One node, no kube-proxy and no CoreDNS: a pod cannot use a Service's
  ClusterIP or DNS name. No resource limits and no eviction, because the kernel has no cpu or
  memory controller. Startup takes about 58 s, most of it the API server (about 12 s) and the
  kubelet.
- **Docker.** A network that the compose file adds must use `driver: pgnet`. Name resolution
  between containers (Docker's embedded DNS needs iptables) was not tested.
- **Other images.** They come through the Wisp relay: slow, and subject to Docker Hub's rate
  limit on the relay's address.
- **Share links.** Browsers accept long fragments, but chat tools can cut long links. The
  examples give fragments under 1 KB; large manifests make longer links.
- **Download size.** In nixpkgs, `kubernetes` is one 97 MB store path with every binary. A
  package with only the four binaries the guest runs, in a binary cache the page can read,
  would save most of it.
- **Browser.** The engine needs JSPI, which Chrome has.
