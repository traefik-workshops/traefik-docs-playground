// Command pgnet is a Docker network driver for kernels without bridge support.
// With -docker-socket, it instead serves the Docker API in front of dockerd
// (see serveDockerAPI).
// Each container gets a veth pair and a /32 route on the host, like the CNI
// ptp plugin; proxy ARP on the host side lets containers of a network reach
// each other through the host. Published ports are served by a TCP proxy, as
// remote drivers handle port mappings themselves.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
)

const gatewayLink = "pgnet0"

func main() {
	socket := flag.String("socket", "/run/docker/plugins/pgnet.sock", "plugin socket")
	dockerSocket := flag.String("docker-socket", "", "Docker API socket to serve, proxying to -engine-socket")
	engineSocket := flag.String("engine-socket", "/run/docker-engine.sock", "dockerd's own API socket")
	flag.Parse()

	if *dockerSocket != "" {
		log.Fatal(serveDockerAPI(*dockerSocket, *engineSocket))
	}

	if err := setup(); err != nil {
		log.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(*socket), 0o755); err != nil {
		log.Fatal(err)
	}
	_ = os.Remove(*socket)
	l, err := net.Listen("unix", *socket)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("listening on %s", *socket)
	log.Fatal(http.Serve(l, newDriver().routes()))
}

func setup() error {
	if err := sysctl("net/ipv4/ip_forward", "1"); err != nil {
		return err
	}
	if exec.Command("ip", "link", "show", gatewayLink).Run() != nil {
		if err := ip("link", "add", gatewayLink, "type", "dummy"); err != nil {
			return err
		}
	}
	return ip("link", "set", gatewayLink, "up")
}

type endpoint struct {
	addr    net.IP
	hostIf  string
	proxies []io.Closer
}

type driver struct {
	mu        sync.Mutex
	gateways  map[string]string
	endpoints map[string]*endpoint
}

func newDriver() *driver {
	return &driver{gateways: map[string]string{}, endpoints: map[string]*endpoint{}}
}

type request struct {
	NetworkID  string
	EndpointID string
	IPv4Data   []struct{ Gateway string }
	Interface  *struct{ Address string }
	Options    map[string]json.RawMessage
}

func (d *driver) routes() http.Handler {
	mux := http.NewServeMux()
	handle := func(name string, fn func(request) (any, error)) {
		mux.HandleFunc("/"+name, func(w http.ResponseWriter, r *http.Request) {
			var req request
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
				reply(w, nil, err)
				return
			}
			resp, err := fn(req)
			if err != nil {
				log.Printf("%s: %v", name, err)
			}
			reply(w, resp, err)
		})
	}
	empty := func(request) (any, error) { return struct{}{}, nil }

	handle("Plugin.Activate", func(request) (any, error) {
		return map[string]any{"Implements": []string{"NetworkDriver"}}, nil
	})
	handle("NetworkDriver.GetCapabilities", func(request) (any, error) {
		return map[string]string{"Scope": "local", "ConnectivityScope": "local"}, nil
	})
	handle("NetworkDriver.CreateNetwork", d.createNetwork)
	handle("NetworkDriver.DeleteNetwork", d.deleteNetwork)
	handle("NetworkDriver.CreateEndpoint", d.createEndpoint)
	handle("NetworkDriver.DeleteEndpoint", d.deleteEndpoint)
	handle("NetworkDriver.EndpointOperInfo", func(request) (any, error) {
		return map[string]any{"Value": map[string]any{}}, nil
	})
	handle("NetworkDriver.Join", d.join)
	handle("NetworkDriver.Leave", d.leave)
	handle("NetworkDriver.ProgramExternalConnectivity", d.programExternalConnectivity)
	handle("NetworkDriver.RevokeExternalConnectivity", d.revokeExternalConnectivity)
	for _, name := range []string{"DiscoverNew", "DiscoverDelete", "AllocateNetwork", "FreeNetwork"} {
		handle("NetworkDriver."+name, empty)
	}
	return mux
}

func reply(w http.ResponseWriter, resp any, err error) {
	w.Header().Set("Content-Type", "application/vnd.docker.plugins.v1+json")
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		resp = map[string]string{"Err": err.Error()}
	}
	_ = json.NewEncoder(w).Encode(resp)
}

func (d *driver) createNetwork(req request) (any, error) {
	if len(req.IPv4Data) == 0 || req.IPv4Data[0].Gateway == "" {
		return nil, errors.New("pgnet needs an IPv4 subnet with a gateway")
	}
	gw, _, err := net.ParseCIDR(req.IPv4Data[0].Gateway)
	if err != nil {
		return nil, err
	}
	if err := ip("addr", "replace", gw.String()+"/32", "dev", gatewayLink); err != nil {
		return nil, err
	}
	d.mu.Lock()
	d.gateways[req.NetworkID] = gw.String()
	d.mu.Unlock()
	return struct{}{}, nil
}

func (d *driver) deleteNetwork(req request) (any, error) {
	d.mu.Lock()
	gw, ok := d.gateways[req.NetworkID]
	delete(d.gateways, req.NetworkID)
	d.mu.Unlock()
	if ok {
		_ = ip("addr", "del", gw+"/32", "dev", gatewayLink)
	}
	return struct{}{}, nil
}

func (d *driver) createEndpoint(req request) (any, error) {
	if req.Interface == nil || req.Interface.Address == "" {
		return nil, errors.New("pgnet needs an address from IPAM")
	}
	addr, _, err := net.ParseCIDR(req.Interface.Address)
	if err != nil {
		return nil, err
	}
	d.mu.Lock()
	d.endpoints[req.EndpointID] = &endpoint{addr: addr}
	d.mu.Unlock()
	return struct{}{}, nil
}

func (d *driver) deleteEndpoint(req request) (any, error) {
	d.mu.Lock()
	ep := d.endpoints[req.EndpointID]
	delete(d.endpoints, req.EndpointID)
	d.mu.Unlock()
	if ep != nil {
		ep.closeProxies()
		if ep.hostIf != "" {
			_ = ip("link", "del", ep.hostIf)
		}
	}
	return struct{}{}, nil
}

func (d *driver) join(req request) (any, error) {
	d.mu.Lock()
	ep := d.endpoints[req.EndpointID]
	gw := d.gateways[req.NetworkID]
	d.mu.Unlock()
	if ep == nil {
		return nil, fmt.Errorf("unknown endpoint %s", req.EndpointID)
	}

	id := req.EndpointID[:10]
	hostIf, peer := "pg"+id, "pgc"+id
	_ = ip("link", "del", hostIf)
	if err := ip("link", "add", hostIf, "type", "veth", "peer", "name", peer); err != nil {
		return nil, err
	}
	if err := ip("link", "set", hostIf, "up"); err != nil {
		return nil, err
	}
	if err := sysctl("net/ipv4/conf/"+hostIf+"/proxy_arp", "1"); err != nil {
		return nil, err
	}
	if err := ip("route", "replace", ep.addr.String()+"/32", "dev", hostIf); err != nil {
		return nil, err
	}

	d.mu.Lock()
	ep.hostIf = hostIf
	d.mu.Unlock()
	return map[string]any{
		"InterfaceName": map[string]string{"SrcName": peer, "DstPrefix": "eth"},
		"Gateway":       gw,
	}, nil
}

func (d *driver) leave(req request) (any, error) {
	d.mu.Lock()
	ep := d.endpoints[req.EndpointID]
	d.mu.Unlock()
	if ep != nil && ep.hostIf != "" {
		ep.closeProxies()
		_ = ip("link", "del", ep.hostIf)
		d.mu.Lock()
		ep.hostIf = ""
		d.mu.Unlock()
	}
	return struct{}{}, nil
}

type portBinding struct {
	Proto    int
	Port     int
	HostIP   string
	HostPort int
}

func (d *driver) programExternalConnectivity(req request) (any, error) {
	d.mu.Lock()
	ep := d.endpoints[req.EndpointID]
	d.mu.Unlock()
	if ep == nil {
		return nil, fmt.Errorf("unknown endpoint %s", req.EndpointID)
	}

	var bindings []portBinding
	if raw, ok := req.Options["com.docker.network.portmap"]; ok {
		if err := json.Unmarshal(raw, &bindings); err != nil {
			return nil, fmt.Errorf("portmap: %w", err)
		}
	}
	var proxies []io.Closer
	for _, b := range bindings {
		if b.Proto != 6 || b.HostPort == 0 {
			continue
		}
		p, err := listenProxy(net.JoinHostPort(b.HostIP, fmt.Sprint(b.HostPort)), net.JoinHostPort(ep.addr.String(), fmt.Sprint(b.Port)))
		if err != nil {
			for _, p := range proxies {
				_ = p.Close()
			}
			return nil, err
		}
		proxies = append(proxies, p)
	}
	d.mu.Lock()
	ep.proxies = append(ep.proxies, proxies...)
	d.mu.Unlock()
	return struct{}{}, nil
}

func (d *driver) revokeExternalConnectivity(req request) (any, error) {
	d.mu.Lock()
	ep := d.endpoints[req.EndpointID]
	d.mu.Unlock()
	if ep != nil {
		ep.closeProxies()
	}
	return struct{}{}, nil
}

func (ep *endpoint) closeProxies() {
	for _, p := range ep.proxies {
		_ = p.Close()
	}
	ep.proxies = nil
}

func listenProxy(listen, target string) (io.Closer, error) {
	l, err := net.Listen("tcp4", listen)
	if err != nil {
		return nil, err
	}
	log.Printf("proxy %s -> %s", listen, target)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go forward(c, target)
		}
	}()
	return l, nil
}

func forward(c net.Conn, target string) {
	defer c.Close()
	u, err := net.Dial("tcp4", target)
	if err != nil {
		log.Printf("proxy to %s: %v", target, err)
		return
	}
	defer u.Close()
	done := make(chan struct{}, 2)
	pipe := func(dst, src net.Conn) {
		_, _ = io.Copy(dst, src)
		if tc, ok := dst.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
		done <- struct{}{}
	}
	go pipe(u, c)
	go pipe(c, u)
	<-done
	<-done
}

func ip(args ...string) error {
	out, err := exec.Command("ip", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("ip %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

func sysctl(name, value string) error {
	return os.WriteFile("/proc/sys/"+name, []byte(value), 0o644)
}
