#!/usr/bin/env bash
# Exercise the released service layout with a real Linux system manager.
set -euo pipefail
[[ $(uname -s) == Linux && $EUID == 0 && $# == 1 ]] || { echo "Usage: sudo bash test/installer/test-systemd.sh PATH_TO_BINARY" >&2; exit 2; }
binary=$(realpath -e -- "$1")
scripts_dir=$(cd -- "$(dirname -- "$0")/../../scripts" && pwd)
installer="$scripts_dir/install.sh"
# GitHub-hosted runners can have a group-writable /opt.
root=$(mktemp -d /var/lib/lili-smoke-XXXXXXXX)
chmod 0755 "$root"
suffix=${root##*-}
suffix=${suffix,,}
names=("qa-$suffix-a" "qa-$suffix-b")
ports=()
cleanup() {
    local name marker
    for name in "${names[@]}"; do
        if getent passwd "lili-agent-$name" >/dev/null; then
            bash "$installer" --instance "$name" --uninstall --non-interactive >/dev/null || true
            userdel "lili-agent-$name" || true
        fi
        marker="/opt/lili-agent-instances/$name"
        if [[ -f $marker && $(cat "$marker") == "$root/$name" ]]; then rm -f -- "$marker"; fi
    done
    rm -rf -- "$root"
}
for name in "${names[@]}"; do
    if getent passwd "lili-agent-$name" >/dev/null; then echo "Test account already exists" >&2; exit 1; fi
done
trap cleanup EXIT
mapfile -t ports < <(python3 - <<'PY'
import socket
from contextlib import ExitStack

with ExitStack() as stack:
    for _ in range(2):
        sock = stack.enter_context(socket.socket())
        sock.bind(("127.0.0.1", 0))
        print(sock.getsockname()[1])
PY
)
for i in 0 1; do
    name=${names[i]}
    access=()
    if ((i == 1)); then access=(--access isolated); fi
    bash "$installer" --instance "$name" --install-dir "$root/$name" --port "${ports[i]}" \
        --non-interactive --binary "$binary" "${access[@]}"
    systemctl is-active --quiet "lili-agent-$name.service"
    curl -fsS --retry 5 --retry-connrefused "http://127.0.0.1:${ports[i]}/login" >/dev/null
    test -s "$root/$name/data/lili.db"
    test "$(stat -c %a "$root/$name/.env")" = 600
    test "$(cat "/opt/lili-agent-instances/$name")" = "$root/$name"
done
listing=$(bash "$installer" --instances)
for name in "${names[@]}"; do
    [[ $listing == *"$name"* ]]
done
first=${names[0]}
second=${names[1]}
if runuser -u "lili-agent-$first" -- test -r "$root/$second/data/lili.db"; then
    echo "An instance can read its neighbor's database" >&2; exit 1
fi
# Exercise the instance-specific renewal hook with a local test lineage.
lineage="$root/test-lineage"
tls="$root/$first/tls"
install -d -m 0750 -o root -g "lili-agent-$first" "$tls"
mkdir "$lineage"
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=localhost \
    -keyout "$lineage/privkey.pem" -out "$lineage/fullchain.pem" 2>/dev/null
printf '%s\n' "$lineage" > "$tls/lineage"
RENEWED_LINEAGE="$lineage" bash "$installer" --tls-only --instance "$first" --deploy
test "$(stat -c '%a %G' "$tls/test-lineage.pem")" = "640 lili-agent-$first"
test ! -e "$root/$second/tls/test-lineage.pem"
cp "$root/$first/.env" "$root/original.env"
bash "$installer" --instance "$first" --non-interactive --binary "$binary"
cmp "$root/original.env" "$root/$first/.env"
test "$(systemctl show "lili-agent-$first.service" --property=ProtectSystem --value)" = no
test "$(systemctl show "lili-agent-$first.service" --property=ProtectHome --value)" = no
test "$(systemctl show "lili-agent-$first.service" --property=NoNewPrivileges --value)" = yes
test "$(systemctl show "lili-agent-$second.service" --property=ProtectSystem --value)" = strict
cmp "$root/original.env" "$root/$first/.env"
bash "$installer" --instance "$first" --non-interactive --binary "$binary" --access isolated
test "$(systemctl show "lili-agent-$first.service" --property=ProtectSystem --value)" = strict
bash "$installer" --instance "$first" --uninstall --non-interactive
test -s "$root/$first/data/lili.db"
cmp "$root/original.env" "$root/$first/.env"
systemctl is-active --quiet "lili-agent-$second.service"
curl -fsS "http://127.0.0.1:${ports[1]}/login" >/dev/null
