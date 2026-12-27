# Runs as namespace root only after independently establishing isolation.
set -euo pipefail
fail(){ printf 'nixnetes inner: %s\n' "$*" >&2; exit 1; }
[ "$#" -eq 6 ] || fail 'invalid inner arguments'
data=$1; node=$2; hostnet=$3; hostmnt=$4; hostuser=$5; hostpid=$6
[[ "$data" = /* && "$(readlink -f -- "$data")" = "$data" && -d "$data" && ! -L "$data" ]] || fail 'noncanonical managed data'
[[ "$(stat -c '%a:%u' -- "$data")" = 700:0 ]] || fail 'managed data must be namespace-root-owned mode 0700'
[[ "$node" =~ ^nn-[0-9a-f]{12}$ ]] || fail 'invalid node name'
[[ "$hostnet" =~ ^net:\[[0-9]+\]$ && "$hostmnt" =~ ^mnt:\[[0-9]+\]$ && "$hostuser" =~ ^user:\[[0-9]+\]$ && "$hostpid" =~ ^pid:\[[0-9]+\]$ ]] || fail 'invalid parent identifiers'
uid="$(id -u)" || fail 'unable to identify child user'
[[ "$uid" = 0 ]] || fail 'not namespace root'
childnet="$(readlink /proc/self/ns/net)" || fail 'net namespace unreadable'
childmnt="$(readlink /proc/self/ns/mnt)" || fail 'mount namespace unreadable'
childuser="$(readlink /proc/self/ns/user)" || fail 'user namespace unreadable'
childpid="$(readlink /proc/self/ns/pid)" || fail 'PID namespace unreadable'
[[ "$childnet" =~ ^net:\[[0-9]+\]$ && "$childmnt" =~ ^mnt:\[[0-9]+\]$ && "$childuser" =~ ^user:\[[0-9]+\]$ && "$childpid" =~ ^pid:\[[0-9]+\]$ ]] || fail 'invalid child namespace identifiers'
[[ "$childnet" != "$hostnet" && "$childmnt" != "$hostmnt" && "$childuser" != "$hostuser" && "$childpid" != "$hostpid" ]] || fail 'namespace separation absent'
[[ "$(findmnt -n -o PROPAGATION --target /)" = private ]] || fail 'mount propagation not private'
for d in /etc /run /var/lib /var/log; do
  mounts="$(findmnt -rn -o TARGET,FSTYPE,PROPAGATION --target "$d")" || fail "copy-up verification failed for $d"
  [[ -n "$mounts" ]] || fail "copy-up target $d absent"
  # RootlessKit can stack multiple valid private tmpfs mounts at /run. Reject
  # any mismatched record; never select one record and ignore another.
  while IFS= read -r line; do
    read -r target fstype propagation extra <<< "$line"
    [[ "$target" = "$d" && "$fstype" = tmpfs && "$propagation" = private && -z "$extra" ]] || fail "copy-up target $d not a private tmpfs"
  done <<< "$mounts"
done
links="$(ip -o link show)"
[[ "$(printf '%s\n' "$links" | cut -d: -f2 | tr -d ' ')" = lo ]] || fail 'unexpected interface in initial isolated network'
r4="$(ip -4 route show default)" || fail 'IPv4 route probe failed'
r6="$(ip -6 route show default)" || fail 'IPv6 route probe failed'
[[ -z "$r4" && -z "$r6" ]] || fail 'unexpected initial default route'
[[ -e /dev/kmsg && ! -L /dev/kmsg ]] || fail 'isolated bind target /dev/kmsg missing'
# The host state root stays 0700. K3s extracts files used by non-root
# pods (notably CoreDNS), so use normal permissions inside the isolated
# child instead of inheriting the CLI/service's restrictive umask.
# API credentials remain explicitly 0600 below.
umask 022
# This is the first state-changing point inside the child namespaces.
ip link set lo up
ip link add dummy0 type veth peer name dummy1
ip link set dummy1 up
ip addr add 10.0.2.100/24 dev dummy0
ip link set dummy0 up
ip route add default via 10.0.2.2 dev dummy0
mount --bind /dev/null /dev/kmsg
printf '1\n' > /proc/sys/net/ipv4/ip_forward
# RootlessKit copy-up entries may be symlinks to host originals. Replace
# only entries under verified private tmpfs roots; do not modify targets.
private_child(){
  local target="$1"
  if [[ -L "$target" ]]; then rm -- "$target"; fi
  if [[ -e "$target" ]]; then
    [[ -d "$target" ]] || fail "unexpected child mount entry $target"
    entries="$(ls -A -- "$target")" || fail "unreadable child mount entry $target"
    [[ -z "$entries" ]] || fail "nonempty child mount entry $target"
  else mkdir -m 0700 -- "$target"
  fi
}
private_child /var/lib/kubelet
private_child /var/log/pods
private_child /var/log/containers
for d in /run/k3s /run/containerd /run/flannel /run/cni /run/systemd /run/user /etc/rancher /etc/cni; do private_child "$d"; done
mkdir -p -- "$data/kl" "$data/logs/pods" "$data/logs/containers"
for d in "$data/kl" "$data/logs/pods" "$data/logs/containers"; do [[ "$(readlink -f -- "$d")" = "$d" && ! -L "$d" ]] || fail 'unsafe managed mount source'; done
mount --bind "$data/kl" /var/lib/kubelet
mount --bind "$data/logs/pods" /var/log/pods
mount --bind "$data/logs/containers" /var/log/containers
# Offline cluster: only preloaded image archives, no external network route.
unset DBUS_SESSION_BUS_ADDRESS DBUS_SYSTEM_BUS_ADDRESS XDG_RUNTIME_DIR || true
exec "$NIXNETES_K3S" server --config "$data/config.yaml" --data-dir "$data/k3s" \
  --write-kubeconfig "$data/kubeconfig" --write-kubeconfig-mode 0600 \
  --disable traefik,servicelb,metrics-server,local-storage --disable-network-policy --disable-helm-controller \
  --node-name "$node" --node-ip 10.0.2.100 --flannel-iface dummy0 --flannel-backend host-gw \
  --snapshotter overlayfs --tls-san 127.0.0.1 \
  --kubelet-arg=feature-gates=KubeletInUserNamespace=true --kube-proxy-arg=conntrack-max-per-core=0 \
  --kube-proxy-arg=masquerade-all=true
