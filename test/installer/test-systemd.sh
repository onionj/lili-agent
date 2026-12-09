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
root_probe=""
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
    if [[ -n $root_probe ]]; then rm -f -- "$root_probe"; fi
    rm -rf -- "$root"
}
for name in "${names[@]}"; do
    if getent passwd "lili-agent-$name" >/dev/null; then echo "Test account already exists" >&2; exit 1; fi
done
trap cleanup EXIT
for i in 0 1; do
    name=${names[i]}
    access=()
    if ((i == 1)); then access=(--access isolated); fi
    bash "$installer" --instance "$name" --install-dir "$root/$name" \
        --non-interactive --binary "$binary" "${access[@]}"
    ports[i]=$(sed -n 's/^SERVER_ADDRESS=127\.0\.0\.1://p' "$root/$name/.env")
    [[ ${ports[i]} =~ ^[0-9]+$ ]]
    systemctl is-active --quiet "lili-agent-$name.service"
    curl -fsS --retry 5 --retry-connrefused "http://127.0.0.1:${ports[i]}/login" >/dev/null
    test -s "$root/$name/data/lili.db"
    test "$(stat -c %a "$root/$name/.env")" = 600
    mode=host
    if ((i == 1)); then mode=isolated; fi
    grep -Fxq "LILI_ACCESS_MODE=$mode" "$root/$name/.env"
    test "$(cat "/opt/lili-agent-instances/$name")" = "$root/$name"
done
listing=$(bash "$installer" --instances)
for name in "${names[@]}"; do
    [[ $listing == *"$name"* ]]
done
first=${names[0]}
second=${names[1]}
if runuser -u "lili-agent-$second" -- test -r "$root/$first/data/lili.db"; then
    echo "An instance can read its neighbor's database" >&2; exit 1
fi
root_probe=$(mktemp /root/lili-smoke-XXXXXXXX)
printf '%s\n' 'fixture readable by root' > "$root_probe"
pid=$(systemctl show "lili-agent-$first.service" --property=MainPID --value)
test "$(awk '/^Uid:/ {print $3}' "/proc/$pid/status")" = 0
cmp "$root_probe" "/proc/$pid/root$root_probe"
test "$(systemctl show "lili-agent-$second.service" --property=User --value)" = "lili-agent-$second"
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
workspace="$root/$first/data/workspace"
guide="$workspace/skills/lili-agent/SKILL.md"
install -m 0600 "$(dirname "$0")/../../internal/tools/testdata/lili-guide-v0.0.12.md" "$guide"
bash "$installer" --instance "$first" --non-interactive --binary "$binary"
cmp "$root/original.env" "$root/$first/.env"
grep -Fq '/refresh_memory' "$guide"
printf '\nLocal customization fixture.\n' >> "$guide"
cp "$guide" "$root/custom-guide.md"
mkdir -- "${guide%/*}/references"
printf '%s\n' 'Local reference fixture.' > "$root/custom-reference.md"
cp "$root/custom-reference.md" "${guide%/*}/references/local.md"
test "$(systemctl show "lili-agent-$first.service" --property=ProtectSystem --value)" = no
test "$(systemctl show "lili-agent-$first.service" --property=ProtectHome --value)" = no
test "$(systemctl show "lili-agent-$first.service" --property=NoNewPrivileges --value)" = no
test "$(systemctl show "lili-agent-$second.service" --property=ProtectSystem --value)" = strict
install -m 0600 "$root_probe" "$workspace/fixture.txt"
ln -s "$root_probe" "$workspace/probe-link"
ln "$root_probe" "$workspace/probe-hardlink"
bash "$installer" --instance "$first" --non-interactive --binary "$binary" --access isolated
grep -Fxq 'LILI_ACCESS_MODE=isolated' "$root/$first/.env"
grep -Fq 'This guide ships with the installed Lili version' "$guide"
! grep -Fq 'Local customization fixture.' "$guide" || exit 1
shopt -s nullglob
local_guides=("$workspace/skills/"lili-agent-local-*)
test "${#local_guides[@]}" = 1
cmp "$root/custom-guide.md" "${local_guides[0]}/SKILL.md"
cmp "$root/custom-reference.md" "${local_guides[0]}/references/local.md"
runuser -u "lili-agent-$first" -- test -r "${local_guides[0]}/references/local.md"
test "$(systemctl show "lili-agent-$first.service" --property=ProtectSystem --value)" = strict
test "$(systemctl show "lili-agent-$first.service" --property=NoNewPrivileges --value)" = yes
test "$(systemctl show "lili-agent-$first.service" --property=User --value)" = "lili-agent-$first"
runuser -u "lili-agent-$first" -- cat "$workspace/fixture.txt" | cmp "$root_probe" -
test "$(stat -c %u "$root_probe")" = 0
test "$(stat -c %u "$workspace/probe-link")" = 0
curl -fsS "http://127.0.0.1:${ports[0]}/login" >/dev/null
bash "$installer" --instance "$first" --non-interactive --binary "$binary" --access host
local_guides=("$workspace/skills/"lili-agent-local-*)
test "${#local_guides[@]}" = 1
cmp "$root/custom-guide.md" "${local_guides[0]}/SKILL.md"
cmp "$root/custom-reference.md" "${local_guides[0]}/references/local.md"
test "$(systemctl show "lili-agent-$first.service" --property=User --value)" = root
test "$(stat -c %u "$workspace/fixture.txt")" = 0
cmp "$root_probe" "$workspace/fixture.txt"
bash "$installer" --instance "$first" --uninstall --non-interactive
test -s "$root/$first/data/lili.db"
cmp "$root/original.env" "$root/$first/.env"
systemctl is-active --quiet "lili-agent-$second.service"
curl -fsS "http://127.0.0.1:${ports[1]}/login" >/dev/null
