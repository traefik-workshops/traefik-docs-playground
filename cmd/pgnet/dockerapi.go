package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"regexp"
	"strconv"
)

// serveDockerAPI proxies the Docker API from listen to dockerd's socket.
//
// dockerd fills a container's NetworkSettings.Ports only from its built-in
// drivers (daemon/network.go getEndpointPortMapInfo type-asserts the driver's
// data), so containers on a pgnet network show no ports. Traefik's Docker
// provider reads the backend port from there; the proxy adds the exposed and
// published ports to container inspect responses, as the bridge driver would.
func serveDockerAPI(listen, engine string) error {
	proxy := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.Out.URL.Scheme = "http"
			r.Out.URL.Host = "docker"
		},
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", engine)
			},
		},
		FlushInterval:  -1,
		ModifyResponse: addPorts,
	}

	_ = os.Remove(listen)
	l, err := net.Listen("unix", listen)
	if err != nil {
		return err
	}
	if err := os.Chmod(listen, 0o660); err != nil {
		return err
	}
	log.Printf("proxying the Docker API from %s to %s", listen, engine)
	return http.Serve(l, proxy)
}

var inspectPath = regexp.MustCompile(`^(/v[0-9.]+)?/containers/[^/]+/json$`)

func addPorts(resp *http.Response) error {
	if resp.Request.Method != http.MethodGet || resp.StatusCode != http.StatusOK || !inspectPath.MatchString(resp.Request.URL.Path) {
		return nil
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		return err
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))

	var c map[string]json.RawMessage
	if json.Unmarshal(body, &c) != nil {
		return nil
	}
	var cfg struct{ ExposedPorts map[string]json.RawMessage }
	var host struct{ PortBindings map[string]json.RawMessage }
	var settings map[string]json.RawMessage
	if json.Unmarshal(c["Config"], &cfg) != nil || json.Unmarshal(c["HostConfig"], &host) != nil || json.Unmarshal(c["NetworkSettings"], &settings) != nil {
		return nil
	}
	ports := map[string]json.RawMessage{}
	_ = json.Unmarshal(settings["Ports"], &ports)
	if len(ports) > 0 || len(cfg.ExposedPorts) == 0 {
		return nil
	}
	for port := range cfg.ExposedPorts {
		ports[port] = json.RawMessage("null")
	}
	for port, bindings := range host.PortBindings {
		ports[port] = bindings
	}

	if settings["Ports"], err = json.Marshal(ports); err != nil {
		return err
	}
	if c["NetworkSettings"], err = json.Marshal(settings); err != nil {
		return err
	}
	patched, err := json.Marshal(c)
	if err != nil {
		return err
	}
	resp.Body = io.NopCloser(bytes.NewReader(patched))
	resp.ContentLength = int64(len(patched))
	resp.Header.Set("Content-Length", strconv.Itoa(len(patched)))
	return nil
}
