# Traefik Playground

Try Traefik in your browser. The page boots a Linux VM, compiled to WebAssembly, that runs
Traefik with the File, Docker or Kubernetes provider. No server is involved.

**[Open the playground](https://traefik-workshops.github.io/traefik-docs-playground/)** (Chrome)

![The playground with the File provider](docs/screenshot.png)

- Pick a provider and an example.
- Edit the Traefik configuration (static file, compose file or Helm values) and the workloads, then press **Apply**.
- Send requests from the terminal and read the Traefik logs.
- **Share** gives a link that holds your whole workspace.

## How it works

The VM runs on [unkernel](https://www.npmjs.com/package/unkernel). Packages come from
cache.nixos.org, and the browser keeps them for the next visit. Docker and Kubernetes run with
crun without cgroups, and with a small network driver ([`cmd/pgnet`](cmd/pgnet)), because the
guest kernel has no bridge and no netfilter.

## Run it locally

```bash
go run ./cmd/build
```

```bash
go run ./cmd/serve -dir web
```

Then open http://127.0.0.1:8765. To add an example, create
`playground/examples/<provider>/<name>/` and run `cmd/build` again.
