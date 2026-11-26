#!/bin/sh
# Starts a one-node Kubernetes cluster (etcd, kube-apiserver, controller
# manager, scheduler, kubelet with containerd), installs Traefik with Helm
# and applies the workspace's manifests.
#
# The guest kernel has cgroup v2 with only the pids controller, no BPF and no
# netfilter. So crun runs containers without cgroups, the kubelet skips its
# cgroup-based features, pods get their network from the CNI ptp plugin (no
# bridge, no iptables), and no kube-proxy runs.
set -eu
SRC=$(cd "$(dirname "$0")" && pwd)
. "$SRC/../lib.sh"

K=$PG/kubernetes
PKI=$SRC/pki
NODE_IP=10.42.255.1
# The kubernetes Service's ClusterIP is a local address and the API server
# listens on :443, so pods reach it without kube-proxy.
API_IP=10.43.0.1
export KUBECONFIG=${KUBECONFIG:-${HOME:-/root}/.kube/config}
mkdir -p "$K" "$(dirname "$KUBECONFIG")" /etc/cni/net.d /var/lib/kubelet /usr/local/bin

ip link show dummy0 >/dev/null 2>&1 || ip link add dummy0 type dummy
ip link set dummy0 up
ip addr add "$NODE_IP/32" dev dummy0 2>/dev/null || true
ip addr add "$API_IP/32" dev dummy0 2>/dev/null || true

echo "playground-admin-token,admin,admin,system:masters" >"$K/tokens.csv"
cat >"$KUBECONFIG" <<EOF
apiVersion: v1
kind: Config
clusters:
  - name: playground
    cluster:
      server: https://127.0.0.1:443
      certificate-authority-data: $(base64 "$PKI/ca.crt" | tr -d '\n')
users:
  - name: admin
    user:
      token: playground-admin-token
contexts:
  - name: playground
    context:
      cluster: playground
      user: admin
current-context: playground
EOF

step "Starting etcd"
daemon "$LOGS/etcd.log" etcd \
	--data-dir "$K/etcd" \
	--listen-client-urls http://127.0.0.1:2379 \
	--advertise-client-urls http://127.0.0.1:2379 \
	--listen-peer-urls http://127.0.0.1:2380 \
	--initial-advertise-peer-urls http://127.0.0.1:2380 \
	--initial-cluster default=http://127.0.0.1:2380 \
	--log-level warn

step "Starting kube-apiserver"
daemon "$LOGS/kube-apiserver.log" kube-apiserver \
	--etcd-servers=http://127.0.0.1:2379 \
	--bind-address=0.0.0.0 \
	--secure-port=443 \
	--advertise-address="$NODE_IP" \
	--tls-cert-file="$PKI/apiserver.crt" \
	--tls-private-key-file="$PKI/apiserver.key" \
	--client-ca-file="$PKI/ca.crt" \
	--token-auth-file="$K/tokens.csv" \
	--authorization-mode=Node,RBAC \
	--service-account-issuer=https://kubernetes.default.svc \
	--service-account-key-file="$PKI/sa.pub" \
	--service-account-signing-key-file="$PKI/sa.key" \
	--service-cluster-ip-range=10.43.0.0/16 \
	--kubelet-preferred-address-types=InternalIP \
	--enable-priority-and-fairness=false \
	--profiling=false
wait_for 180 kubectl get --raw=/readyz || fail "kube-apiserver did not become ready" "$LOGS/kube-apiserver.log"

step "Starting the controller manager, the scheduler and containerd"
daemon "$LOGS/kube-controller-manager.log" kube-controller-manager \
	--kubeconfig="$KUBECONFIG" \
	--leader-elect=false \
	--service-account-private-key-file="$PKI/sa.key" \
	--root-ca-file="$PKI/ca.crt" \
	--use-service-account-credentials=false \
	--controllers='*,-nodeipam' \
	--profiling=false
daemon "$LOGS/kube-scheduler.log" kube-scheduler \
	--kubeconfig="$KUBECONFIG" \
	--leader-elect=false \
	--profiling=false

printf '#!/bin/sh\nexec %s --cgroup-manager=disabled "$@"\n' "$(command -v crun)" >/usr/local/bin/crun-nocgroup
chmod +x /usr/local/bin/crun-nocgroup
cat >/etc/cni/net.d/10-ptp.conflist <<EOF
{
  "cniVersion": "1.0.0",
  "name": "pods",
  "plugins": [{
    "type": "ptp",
    "ipMasq": false,
    "ipam": {"type": "host-local", "ranges": [[{"subnet": "10.42.0.0/24"}]], "routes": [{"dst": "0.0.0.0/0"}]}
  }]
}
EOF
cat >"$K/containerd.toml" <<EOF
version = 3
root = "$K/containerd"
state = "/run/containerd"
[plugins.'io.containerd.cri.v1.runtime'.containerd]
  default_runtime_name = 'crun'
[plugins.'io.containerd.cri.v1.runtime'.containerd.runtimes.crun]
  runtime_type = 'io.containerd.runc.v2'
[plugins.'io.containerd.cri.v1.runtime'.containerd.runtimes.crun.options]
  BinaryName = '/usr/local/bin/crun-nocgroup'
[plugins.'io.containerd.cri.v1.runtime'.cni]
  bin_dirs = ['$(dirname "$(command -v ptp)")']
  conf_dir = '/etc/cni/net.d'
[plugins.'io.containerd.cri.v1.images'.pinned_images]
  sandbox = 'registry.k8s.io/pause:3.10.1'
EOF
daemon "$LOGS/containerd.log" containerd --config "$K/containerd.toml"
wait_for 30 test -S /run/containerd/containerd.sock || fail "containerd did not start" "$LOGS/containerd.log"
for img in "$PLAYGROUND"/images/*.tar; do
	[ -f "$img" ] && ctr --namespace k8s.io images import "$img" >/dev/null
done

step "Starting the kubelet"
cat >"$K/kubelet.yaml" <<EOF
apiVersion: kubelet.config.k8s.io/v1beta1
kind: KubeletConfiguration
authentication: {anonymous: {enabled: true}, webhook: {enabled: false}}
authorization: {mode: AlwaysAllow}
cgroupDriver: cgroupfs
cgroupsPerQOS: false
enforceNodeAllocatable: []
failSwapOn: false
protectKernelDefaults: true
localStorageCapacityIsolation: false
evictionHard: {}
resolvConf: ""
containerRuntimeEndpoint: unix:///run/containerd/containerd.sock
EOF
# protectKernelDefaults checks sysctls the kubelet would otherwise set. Two
# are not in this kernel (no CONFIG_KEYS, no panic tuning), so the kubelet
# reads a copy of /proc/sys/kernel with them added.
echo 1 >/proc/sys/vm/overcommit_memory
echo 0 >/proc/sys/vm/panic_on_oom
# Traefik runs on the host network as a non-root user and listens on :80.
echo 0 >/proc/sys/net/ipv4/ip_unprivileged_port_start
if [ ! -f /proc/sys/kernel/keys/root_maxkeys ]; then
	fake=/run/playground-sysctl-kernel
	mkdir -p "$fake/keys" "$fake/random"
	for f in /proc/sys/kernel/* /proc/sys/kernel/random/*; do
		[ -f "$f" ] && cat "$f" >"$fake/${f#/proc/sys/kernel/}" 2>/dev/null || true
	done
	echo 10 >"$fake/panic"
	echo 1 >"$fake/panic_on_oops"
	echo 1000000 >"$fake/keys/root_maxkeys"
	echo 25000000 >"$fake/keys/root_maxbytes"
	mount --bind "$fake" /proc/sys/kernel
fi
daemon "$LOGS/kubelet.log" kubelet \
	--config="$K/kubelet.yaml" \
	--kubeconfig="$KUBECONFIG" \
	--hostname-override=playground \
	--node-ip="$NODE_IP"
node_ready() { kubectl get node playground 2>/dev/null | grep -q ' Ready'; }
wait_for 180 node_ready || fail "the node did not become ready" "$LOGS/kubelet.log"

step "Installing Traefik with Helm and applying the manifests"
if sh "$SRC/apply.sh"; then
	step "Waiting for Traefik (the first run pulls its image)"
	kubectl -n traefik rollout status deployment/traefik --timeout=300s ||
		printf '\033[33mTraefik is not ready yet: kubectl -n traefik describe pod\033[0m\n'
else
	printf '\033[33mApply failed; fix the workspace and press Apply to retry.\033[0m\n'
fi

step "Ready"
cat <<EOF

  Kubernetes     one node, kubectl is configured; no kube-proxy, so ClusterIPs do not route
  Traefik        Helm release traefik in namespace traefik, on the host network: :80, :8443, :8080
  Workspace      $WS/values.yaml is the Helm values, the other files are manifests

EOF
