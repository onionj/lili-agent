#!/usr/bin/env bash
set +x
set -euo pipefail
umask 077

fail() { printf 'Error: %s\n' "$*" >&2; exit 1; }
valid_port() { [[ $1 =~ ^[0-9]{1,5}$ ]] && ((10#$1 >= 1 && 10#$1 <= 65535)); }
valid_listen_address() {
    [[ $1 =~ ^([A-Za-z0-9.-]*|\[[0-9A-Fa-f:]+\]):([0-9]{1,5})$ ]] && valid_port "${1##*:}"
}

configure_https() (
    if [[ ${1:-} == --help ]]; then
        printf 'Usage: sudo bash install.sh --tls-only [--instance NAME] panel.example.com admin@example.com [port]\n'
        exit
    fi
    instance=default
    if [[ ${1:-} == --instance ]]; then
        (($# >= 2)) || fail 'Missing instance name.'
        instance=$2
        shift 2
    fi
    [[ $instance =~ ^[a-z][a-z0-9-]{0,19}$ && $instance != *- ]] || fail 'Invalid instance name.'
    account=lili-agent
    [[ $instance == default ]] || account="lili-agent-$instance"
    service="$account.service"
    [[ $EUID == 0 ]] || fail 'Run with sudo.'
    fragment=$(systemctl show "$service" --property=FragmentPath --value)
    [[ -n $fragment ]] || fail "Install $service first."
    fragment=$(realpath -e -- "$fragment")
    root=$(dirname -- "$fragment")
    [[ $fragment == "$root/$service" && $root =~ ^/[a-zA-Z0-9_./-]+$ ]] || fail 'Unexpected service path.'
    [[ $(systemctl show "$service" --property=WorkingDirectory --value) == "$root" ]] || fail 'Unexpected service working directory.'
    tls="$root/tls"
    config="$root/.env"
    hook="$root/enable-tls.sh"
    [[ ! -L $tls ]] || fail 'TLS directory must not be a symlink.'

    deploy() {
        local lineage=$1 staged bundle
        bundle="$tls/${lineage##*/}.pem"
        [[ -s $lineage/fullchain.pem && -s $lineage/privkey.pem ]] || fail 'Certbot did not supply a certificate and key.'
        staged=$(mktemp "$tls/.panel.XXXXXXXX")
        if ! cat "$lineage/fullchain.pem" "$lineage/privkey.pem" > "$staged" ||
            ! chown "root:$account" "$staged" || ! chmod 0640 "$staged" ||
            ! mv -fT -- "$staged" "$bundle"; then
            rm -f -- "$staged"
            fail 'Could not install the certificate and key.'
        fi
    }

    if [[ ${1:-} == --deploy ]]; then
        if [[ -n ${RENEWED_LINEAGE:-} && -f $tls/lineage && $RENEWED_LINEAGE == "$(cat "$tls/lineage")" ]]; then
            deploy "$RENEWED_LINEAGE"
            systemctl try-restart "$service"
        fi
        exit
    fi

    (($# >= 2 && $# <= 4)) || fail 'Supply the public domain and Certbot account email. See --help.'
    domain=$1
    email=$2
    port=${3:-8443}
    bind_host=${4-0.0.0.0}
    valid_listen_address "$bind_host:$port" || fail "Invalid HTTPS listen address."
    [[ $domain =~ ^[a-zA-Z0-9]([a-zA-Z0-9.-]*[a-zA-Z0-9])?$ && $domain == *.* ]] ||
        fail 'Supply a DNS hostname such as panel.example.com.'
    [[ $email =~ ^[^[:space:]@]+@[^[:space:]@]+$ && $email != -* ]] || fail 'Supply a valid email.'
    [[ $port =~ ^[0-9]{1,5}$ ]] && ((10#$port >= 1024 && 10#$port <= 65535)) ||
        fail 'Choose an unprivileged HTTPS port between 1024 and 65535.'
    [[ -f $config && ! -L $config ]] || fail 'Install Lili first. A linked configuration must be edited directly.'
    command -v certbot >/dev/null || fail 'Install Certbot with your OS package manager first.'
    command -v curl >/dev/null || fail 'Install curl to check the HTTPS listener.'
    command -v flock >/dev/null || fail 'Install util-linux for flock.'

    if [[ ${install_lock_held:-false} != true ]]; then
        exec 9>"$root/.install.lock"
        flock -n 9 || fail 'Another installer is already running.'
    fi
    install -d -m 0750 -o root -g "$account" "$tls"
    if [[ $(realpath -- "$0") != "$(realpath -- "$root")/enable-tls.sh" ]]; then
        staged_hook=$(mktemp "$root/.tls-hook.XXXXXXXX")
        install -m 0755 "$0" "$staged_hook"
        mv -fT -- "$staged_hook" "$hook"
    fi

    port=$((10#$port))
    cert_prefix=lili-panel
    [[ $instance == default ]] || cert_prefix="lili-instance-${#instance}-${instance}"
    name="$cert_prefix-$(printf '%s' "$domain" | tr '[:upper:]' '[:lower:]')"
    bundle="$tls/$name.pem"
    lineage="/etc/letsencrypt/live/$name"
    certbot certonly --standalone --non-interactive --agree-tos --keep-until-expiring \
        --cert-name "$name" --domains "$domain" --email "$email" --deploy-hook "$hook --tls-only --instance $instance --deploy"
    deploy "$lineage"

    previous=$(mktemp "$root/.env.before-tls.XXXXXXXX")
    staged=$(mktemp "$root/.env.tls.XXXXXXXX")
    cp -- "$config" "$previous"
    cat "$config" > "$staged"
    printf '\nSERVER_ADDRESS=%s:%s\nHOST_URL=https://%s:%s\nTLS_CERT_FILE=%s\nTLS_KEY_FILE=%s\n' \
        "$bind_host" "$port" "$domain" "$port" "$bundle" "$bundle" >> "$staged"
    mv -fT -- "$staged" "$config"
    probe=$bind_host
    case "$probe" in ""|0.0.0.0|localhost) probe=127.0.0.1 ;; "[::]") probe="[::1]" ;; esac
    if ! systemctl restart "$service" ||
        ! curl --fail --silent --show-error --noproxy '*' --output /dev/null --connect-timeout 2 --max-time 5 \
            --retry 4 --retry-connrefused --connect-to "$domain:$port:$probe:$port" "https://$domain:$port/login"; then
        rollback=$(mktemp "$root/.env.rollback.XXXXXXXX")
        cp -- "$previous" "$rollback"
        mv -fT -- "$rollback" "$config"
        systemctl restart "$service" || true
        fail "HTTPS did not start. Previous settings restored from $previous."
    fi
    lineage_file=$(mktemp "$tls/.lineage.XXXXXXXX")
    printf '%s\n' "$lineage" > "$lineage_file"
    mv -fT -- "$lineage_file" "$tls/lineage"
    printf 'TLS configured at https://%s:%s. Previous configuration: %s\n' "$domain" "$port" "$previous"
)

install_lock_held=false
if [[ ${1:-} == --tls-only ]]; then
    configure_https "${@:2}"
    exit
fi

usage() {
    cat <<'HELP'
Install Lili Agent as a Linux systemd service.

  sudo bash scripts/install.sh                    Install the latest release
  sudo bash scripts/install.sh --version v0.1.0    Install a specific release
  sudo bash scripts/install.sh --binary ./dist/lili-agent

Run the same command to update. Existing config and data are reused.
Options:
  --instance NAME         Select default or a named instance (lowercase letters, digits, hyphens)
  --install-dir PATH      Choose a dedicated directory on first install
  --port PORT             Select the listen port on install or explicitly change it
  --access isolated|host  Run as an isolated service account or as root
  --instances             List installed and retained instances with their paths
  --non-interactive       Use defaults if no configuration exists
  --configure             Review and edit existing settings interactively
  --config-file FILE      Import an existing .env on first install
  --release-url URL       HTTPS release endpoint for a compatible mirror
  --list                  List recent GitHub releases
  --pre                   Install the latest published GitHub pre-release
  --status                Show service status and configuration path
  --uninstall             Remove the service and binary, keeping configuration and data
HELP
}

version=""
binary=""
interactive=true
config_file=""
releases=https://github.com/onionj/lili-agent/releases
action=install
pre=false
configure=false
instance=""
requested_dir=""
requested_port=""
requested_access=""
while (($#)); do
    case "$1" in
        --version|-v|--binary|--config-file|--release-url|--instance|--install-dir|--port|--access)
            if (($# < 2)) || [[ -z $2 || $2 == --* ]]; then
                printf 'Missing value for %s\n' "$1" >&2
                exit 2
            fi
            case "$1" in
                --version|-v) version=$2 ;;
                --instance) instance=$2 ;;
                --install-dir) requested_dir=$2 ;;
                --port) requested_port=$2 ;;
                --access) requested_access=$2 ;;
                --binary) binary=$2 ;;
                --config-file) config_file=$2 ;;
                --release-url) releases=${2%/} ;;
            esac
            shift 2
            ;;
        --non-interactive) interactive=false; shift ;;
        --list|--instances|--status|--uninstall)
            [[ $action == install ]] || { printf 'Choose only one action.\n' >&2; exit 2; }
            action=${1#--}
            shift
            ;;
        --pre) pre=true; shift ;;
        --configure) configure=true; shift ;;
        -h|--help) usage; exit 0 ;;
        *) printf 'Unknown option: %s\n' "$1" >&2; usage >&2; exit 2 ;;
    esac
done

if $configure && [[ $action != install ]]; then
    fail "--configure cannot be combined with --$action."
fi
registry=/opt/lili-agent-instances
default_dir=/opt/lili

valid_name() { [[ $1 =~ ^[a-z][a-z0-9-]{0,19}$ && $1 != *- ]]; }

# Existing ancestors must be real root-owned directories that only root can write.
trusted_directory() {
    local path=$1 mode
    while [[ $path != / ]]; do
        [[ ! -L $path ]] || fail "Symlink directory: $path"
        if [[ -e $path ]]; then
            [[ -d $path && $(stat -c %u -- "$path") == 0 ]] || fail "Expected a root-owned directory: $path"
            mode=$(stat -c %a -- "$path")
            (( (8#$mode & 0022) == 0 )) || fail "Group or world writable directory: $path"
        fi
        path=${path%/*}
        [[ -n $path ]] || break
    done
}

valid_path() {
    [[ $1 =~ ^(/[A-Za-z0-9._-]+){2,}$ && $1/ != *'/../'* && $1/ != *'/./'* ]]
}

# Registry entries are root-written data, never shell code.
known_names() {
    local entry
    if [[ ! -f $registry/default && ( -f $default_dir/lili-agent.service || ( -f $default_dir/.env && -f $default_dir/.install.lock && -d $default_dir/data ) ) ]]; then
        printf '%s\n' default
    fi
    for entry in "$registry"/*; do
        [[ -f $entry ]] || continue
        valid_name "${entry##*/}" || fail 'Invalid instance registry entry.'
        printf '%s\n' "${entry##*/}"
    done
}

instance_dir() {
    local name=$1 dir
    if [[ -f $registry/$name ]]; then
        [[ ! -L $registry/$name ]] || fail 'Linked instance registry entry.'
        IFS= read -r dir < "$registry/$name" || fail 'Unreadable instance registry entry.'
    elif [[ $name == default ]]; then dir=$default_dir
    else dir=$default_dir-$name
    fi
    valid_path "$dir" || fail 'Invalid instance directory.'
    printf '%s\n' "$dir"
}

list_instances() {
    local names name dir state
    names=$(known_names)
    local units unit_name
    # Some systemd versions return an error when a pattern matches no unit files.
    units=$(systemctl list-unit-files --type=service --full --no-legend --no-pager) ||
        fail 'Could not list systemd units.'
    while IFS= read -r name; do
        [[ -n $name ]] || continue
        dir=$(instance_dir "$name")
        state=retained
        if [[ -f $dir/lili-agent ]]; then state=installed; fi
        printf '%s  %s  %s\n' "$name" "$dir" "$state"
    done <<< "$names"
    while read -r unit_name _; do
        case "$unit_name" in
            lili-agent.service) name=default ;;
            lili-agent-*.service) name=${unit_name#lili-agent-}; name=${name%.service} ;;
            *) continue ;;
        esac
        if ! grep -Fxq -- "$name" <<< "$names"; then
            printf '%s  %s  unmanaged\n' "$name" "$unit_name"
        fi
    done <<< "$units"
}

download() {
    local -a options=(--fail --silent --show-error --location --proto '=https' --proto-redir '=https'
        --connect-timeout 10 --max-time 120 --retry 1)
    curl "${options[@]}" "$@" || curl -4 "${options[@]}" "$@"
}

github_releases() {
    command -v curl >/dev/null && command -v jq >/dev/null || fail 'Install curl and jq for release discovery.'
    download 'https://api.github.com/repos/onionj/lili-agent/releases?per_page=30'
}

[[ $releases == https://* ]] || fail 'The release endpoint must use HTTPS.'
if [[ $action == list ]]; then
    github_releases | jq -r '.[] | select(.draft | not) | [.tag_name, (if .prerelease then "pre-release" else "stable" end)] | @tsv'
    exit
fi
[[ -z $version || -z $binary ]] || fail 'Choose either --version or --binary.'
if $pre && [[ -n $version || -n $binary || $releases != 'https://github.com/onionj/lili-agent/releases' ]]; then
    fail '--pre uses GitHub release discovery. Use --version for an explicit tag or mirror.'
fi
[[ $(uname -s) == Linux ]] || fail 'The service installer requires Linux. Use Docker or run the binary directly on macOS.'
[[ -d /run/systemd/system ]] || fail 'A running systemd installation is required.'
command -v systemctl >/dev/null || fail 'systemctl was not found.'
trusted_directory "$registry"
if [[ $action == instances ]]; then
    instances=$(list_instances)
    printf '%s\n' "${instances:-No Lili instances found.}"
    exit
fi
[[ $action == status || $EUID == 0 ]] || fail 'Run the installer with sudo.'
[[ -z $requested_port ]] || valid_port "$requested_port" || fail 'Invalid --port (expected 1–65535).'
if [[ -n $requested_port && $action != install ]]; then fail '--port requires an install or configure action.'; fi
if [[ -n $requested_access ]]; then
    [[ $action == install ]] || fail '--access requires an install or configure action.'
    [[ $requested_access == isolated || $requested_access == host ]] || fail 'Choose isolated or host for --access.'
fi
if $configure && ! $interactive; then fail '--configure requires an interactive terminal.'; fi

if $interactive && [[ $action == install ]]; then
    if ! { exec 8<>/dev/tty; } 2>/dev/null; then
        fail 'No interactive terminal. Use --non-interactive for unattended installs.'
    fi
    if [[ -z $instance ]]; then
        instances=$(list_instances)
        if [[ -n $instances ]]; then
            default_instance=$(known_names)
            if grep -Fxq default <<< "$default_instance"; then
                default_instance=default
            elif [[ $default_instance == *$'\n'* ]]; then
                default_instance=""
            fi
            printf '%s\n' "$instances" >&8
            if [[ -n $default_instance ]]; then
                printf 'Instance name [%s], or enter a new name to add another: ' "$default_instance" >&8
            else
                printf 'Instance name (existing to update, or new to install): ' >&8
            fi
            IFS= read -r instance <&8 || fail 'Installation canceled.'
            instance=${instance:-$default_instance}
            [[ -n $instance ]] || fail 'Enter an instance name to continue.'
        else
            printf 'No Lili instances found.\n' >&8
        fi
    fi
fi
instance=${instance:-default}
valid_name "$instance" || fail 'Choose a name of up to 20 lowercase letters, digits and hyphens, starting with a letter.'
service=lili-agent
[[ $instance == default ]] || service="lili-agent-$instance"

if [[ $action != status ]]; then
    command -v flock >/dev/null || fail 'Install util-linux for flock.'
    install -d -m 0755 -o root -g root "$registry"
    exec 7<"$registry"
    flock -n 7 || fail 'Another installer is already running.'
fi
names=$(known_names)
install_dir=$(instance_dir "$instance")
known=false
while IFS= read -r name; do
    [[ $name != "$instance" ]] || known=true
done <<< "$names"
if [[ -n $requested_dir ]]; then
    valid_path "$requested_dir" || fail 'Choose an absolute, dedicated installation path without spaces or traversal.'
    if $known && [[ $install_dir != "$requested_dir" ]]; then fail "Existing instance uses $install_dir."; fi
    install_dir=$requested_dir
fi
trusted_directory "$install_dir"
case "$install_dir/" in "$registry/"*|/etc/*|/proc/*|/sys/*|/dev/*|/run/*|/home/*|/root/*|/tmp/*)
    fail 'Choose a persistent application directory such as /opt/lili or /srv/lili.' ;;
esac
data_dir="$install_dir/data"
config="$install_dir/.env"
unit="$install_dir/$service.service"
target="$install_dir/lili-agent"

if [[ $action == status ]]; then
    $known || fail "Unknown instance: $instance"
    printf 'Configuration: %s\nData directory (default): %s\n' "$config" "$data_dir"
    systemctl status "$service.service" --no-pager
    exit
fi
if ! $known; then
    [[ $action != uninstall && $configure == false ]] || fail "Unknown instance: $instance"
    if [[ -d $install_dir && -n $(ls -A -- "$install_dir") ]]; then
        fail 'Choose a new or empty installation directory.'
    fi
fi
while IFS= read -r name; do
    [[ -n $name && $name != "$instance" ]] || continue
    other=$(instance_dir "$name")
    if [[ "$install_dir/" == "$other/"* || "$other/" == "$install_dir/"* ]]; then
        fail "Directory overlaps instance $name."
    fi
done <<< "$names"

if ! fragment=$(systemctl show "$service.service" --property=FragmentPath --value); then
    load_state=$(systemctl show "$service.service" --property=LoadState --value || true)
    [[ $load_state == not-found ]] || fail 'Could not query systemd.'
    fragment=""
fi
if [[ -n $fragment ]]; then
    [[ -f $unit && $(realpath -- "$fragment") == "$(realpath -- "$unit")" ]] ||
        fail "Existing unit is managed at $fragment. Migrate it explicitly first."
fi
for file in "$config" "$unit" "$target" "$install_dir/.install.lock" "$data_dir"; do
    [[ ! -L $file ]] || fail "Refusing linked installation file: $file"
    if [[ -e $file && $file != "$data_dir" ]]; then
        [[ -f $file && $(stat -c %u -- "$file") == 0 ]] || fail "Expected a root-owned file: $file"
        mode=$(stat -c %a -- "$file")
        (( (8#$mode & 0022) == 0 )) || fail "Unsafe file permissions: $file"
    fi
done
register_instance() {
    if [[ ! -f $registry/$instance ]]; then
        local marker
        marker=$(mktemp "$registry/.entry.XXXXXXXX")
        printf '%s\n' "$install_dir" > "$marker"
        chmod 0644 "$marker"
        mv -T -- "$marker" "$registry/$instance"
    fi
}
lock_directory() {
    exec 9>"$install_dir/.install.lock"
    flock -n 9 || fail 'Another installer is already running.'
}
if $known && [[ -d $install_dir ]]; then lock_directory; fi

if [[ $action == uninstall ]]; then
    register_instance
    if [[ -n $fragment ]]; then
        systemctl stop "$service.service"
        systemctl disable "$service.service"
    fi
    rm -f -- "$target" "$unit"
    systemctl daemon-reload
    printf 'Service removed. Configuration and data remain under %s.\n' "$install_dir"
    exit
fi
for tool in useradd runuser getent install mktemp flock; do
    command -v "$tool" >/dev/null || fail "Required command not found: $tool"
done
if [[ -n $config_file ]]; then
    [[ -f $config_file && -r $config_file ]] || fail 'The supplied configuration file is not readable.'
fi

if $configure && ! $pre && [[ -z $binary && -z $version && -x $target ]]; then
    binary=$target
fi

tmp_dir=$(mktemp -d)
staged_binary=""
staged_unit=""
tty_state=""
trap 'if [[ -n $tty_state ]]; then stty "$tty_state" <&8; fi; rm -rf -- "$tmp_dir"; if [[ -n $staged_binary ]]; then rm -f -- "$staged_binary"; fi; if [[ -n $staged_unit ]]; then rm -f -- "$staged_unit"; fi' EXIT

if [[ -z $binary ]]; then
    for tool in curl sha256sum tar awk; do
        command -v "$tool" >/dev/null || fail "Required command not found: $tool"
    done
    case "$(uname -m)" in
        x86_64) arch=amd64 ;;
        aarch64|arm64) arch=arm64 ;;
        *) fail 'Published Linux binaries support amd64 and arm64.' ;;
    esac
    if $pre; then
        version=$(github_releases | jq -r 'first(.[] | select(.prerelease and (.draft | not)) | .tag_name) // empty')
        [[ -n $version ]] || fail 'No pre-release was found. Use --list to check available releases.'
    fi
    if [[ -z $version ]]; then
        latest_url=$(download --output /dev/null --write-out '%{url_effective}' "$releases/latest") ||
            fail 'Could not find a published release. Build locally and pass --binary.'
        [[ $latest_url == "$releases/tag/"* ]] || fail 'No published release found. Build locally and pass --binary.'
        version=${latest_url##*/}
    fi
    [[ $version != [0-9]* ]] || version="v$version"
    [[ $version =~ ^v[0-9]+\.[0-9]+\.[0-9]+([.-][A-Za-z0-9.-]+)?$ ]] || fail 'Expected a release tag such as v0.1.0.'
    name="lili-agent-${version}-linux-${arch}"
    archive="$name.tar.gz"
    download "$releases/download/$version/$archive" -o "$tmp_dir/$archive" ||
        fail "Could not download $archive."
    download "$releases/download/$version/checksums.txt" -o "$tmp_dir/checksums.txt"
    checksum=$(awk -v name="$archive" '$2 == name || $2 == "*" name {print $1}' "$tmp_dir/checksums.txt")
    [[ $checksum =~ ^[A-Fa-f0-9]{64}$ ]] || fail "No unique checksum for $archive."
    (cd "$tmp_dir" && printf '%s  %s\n' "$checksum" "$archive" | sha256sum --check --status) ||
        fail "Checksum verification failed for $archive."
    tar -xOzf "$tmp_dir/$archive" "$name" > "$tmp_dir/lili-agent"
    chmod 0755 "$tmp_dir/lili-agent"
    binary="$tmp_dir/lili-agent"
fi

[[ -f $binary && -r $binary ]] || fail "Binary is not readable: $binary"

if [[ -n $config_file && ( -e $config || -L $config ) ]]; then
    fail "Configuration already exists at $config. The installer will not replace it."
fi

# Read exact assignments without executing administrator-supplied configuration.
env_value() {
    awk -v key="$1" '
        { line=$0; sub(/^[[:space:]]*/, "", line)
          if (line ~ ("^" key "[[:space:]]*=")) {
              sub(/^[^=]*=[[:space:]]*/, "", line); sub(/[[:space:]]+$/, "", line)
              if ((substr(line,1,1)=="\"" && substr(line,length(line))=="\"") ||
                  (substr(line,1,1)=="\047" && substr(line,length(line))=="\047"))
                  line=substr(line,2,length(line)-2)
              value=line
          }
        }
        END {print value}' "$2"
}

valid_provider_url() {
    [[ $1 =~ ^https://[^/[:space:]@?#]+(/[^[:space:]]*)?$ ||
       $1 =~ ^http://(localhost|127\.0\.0\.1|\[::1\])(:[0-9]+)?(/[^[:space:]]*)?$ ]]
}

valid_ids() {
    local id
    [[ $1 =~ ^[1-9][0-9]*(,[1-9][0-9]*)*$ ]] || return 1
    local -a ids
    IFS=, read -ra ids <<< "$1"
    for id in "${ids[@]}"; do
        (( ${#id} < 19 )) || { [[ ${#id} == 19 && $id < 9223372036854775808 ]]; } || return 1
    done
}

# Instance configurations and active TCP listeners both reserve ports.
reserved_ports=" "
while IFS= read -r name; do
    [[ -n $name && $name != "$instance" ]] || continue
    other=$(instance_dir "$name")
    trusted_directory "$other"
    [[ ! -L $other/.env ]] || fail "Linked configuration in $other."
    [[ -f $other/.env ]] || continue
    address=$(env_value SERVER_ADDRESS "$other/.env")
    address=${address:-127.0.0.1:8085}
    valid_listen_address "$address" || fail "Could not determine port for instance $name."
    reserved_ports+="$((10#${address##*:})) "
done <<< "$names"

command -v ss >/dev/null || fail 'Install iproute2 for TCP port discovery.'
listeners=$(ss -H -ltn) || fail 'Could not inspect TCP listeners.'
active_ports=" $(awk '{port=$4; sub(/^.*:/,"",port); print port}' <<< "$listeners" | tr '\n' ' ')"
own_port=""
if [[ -f $config ]] && systemctl is-active --quiet "$service.service"; then
    address=$(env_value SERVER_ADDRESS "$config")
    address=${address:-127.0.0.1:8085}
    if valid_listen_address "$address"; then own_port=$((10#${address##*:})); fi
fi
available_port() {
    local port=$((10#$1))
    [[ $reserved_ports != *" $port "* && ( $port == "$own_port" || $active_ports != *" $port "* ) ]]
}

candidate="$tmp_dir/candidate.env"
had_config=false
if [[ -f $config ]]; then
    had_config=true
    cat -- "$config" > "$candidate"
elif [[ -n $config_file ]]; then
    cat -- "$config_file" > "$candidate"
    # systemd supports continued lines and multiline quoted strings. Reject
    # them on import so authorization and path checks see the same assignments.
    awk '
        /^[[:space:]]*([#;]|$)/ {next}
        !/^[[:space:]]*[A-Za-z_][A-Za-z0-9_]*[[:space:]]*=/ {exit 1}
        {
            sub(/^[^=]*=[[:space:]]*/, ""); sub(/[[:space:]]+$/, "")
            if ($0 ~ /\\/) exit 1
            if (substr($0,1,1) == "\047" || substr($0,1,1) == "\"") {
                quote=substr($0,1,1)
                if (length($0)<2 || substr($0,length($0))!=quote || index(substr($0,2,length($0)-2),quote)) exit 1
            }
        }' "$candidate" || fail 'Import requires single-line .env assignments without escapes.'
else
    command -v openssl >/dev/null || fail 'Install OpenSSL to generate initial credentials.'
    port=${requested_port:-8085}
    if [[ -z $requested_port ]]; then
        while ! available_port "$port"; do
            port=$((port+1))
            ((port<=65535)) || fail 'No available listen port.'
        done
    fi
    admin_user=admin
    if $interactive; then
        printf 'Initial admin username [admin]: ' >&8
        IFS= read -r answer <&8 || fail 'Installation canceled.'
        admin_user=${answer:-admin}
        [[ $admin_user =~ ^[A-Za-z0-9_.-]+$ ]] || fail 'Invalid admin username.'
    fi
    admin_password=$(openssl rand -hex 16)
    jwt_secret=$(openssl rand -hex 32)
    swagger_user="docs-$(openssl rand -hex 8)"
    swagger_password=$(openssl rand -hex 16)
    cat > "$candidate" <<CONFIG
SERVER_ADDRESS=127.0.0.1:$port
LILI_DATA_DIR=$data_dir
INITIAL_ADMIN_USER=$admin_user
INITIAL_ADMIN_PASS=$admin_password
JWT_SECRET=$jwt_secret
SWAGGER_USER=$swagger_user
SWAGGER_PASSWORD=$swagger_password
CAPTCHA_ENABLED=true
ROUTER_BASE_URL=https://api.9router.com/v1
ROUTER_MODEL=anthropic/claude-3.5-sonnet
CONFIG
fi

# Retain unrelated lines and comments. Write secrets only through a shell
# builtin into this private file, never through an external command argument.
set_value() {
    local key=$1 value=$2
    printf '%s=%s\n' "$key" "$value" > "$tmp_dir/env-assignment"
    awk -v key="$key" '
        NR == FNR { assignment = $0; next }
        $0 ~ ("^[[:space:]]*" key "[[:space:]]*=") {
            if (!found++) print assignment
            next
        }
        { print }
        END { if (!found) print assignment }
    ' "$tmp_dir/env-assignment" "$candidate" > "$tmp_dir/edited.env"
    rm -f -- "$tmp_dir/env-assignment"
    mv -- "$tmp_dir/edited.env" "$candidate"
}

if [[ -n $requested_port ]]; then
    address=$(env_value SERVER_ADDRESS "$candidate")
    address=${address:-127.0.0.1:8085}
    valid_listen_address "$address" || fail 'Cannot apply --port to an invalid existing SERVER_ADDRESS.'
    set_value SERVER_ADDRESS "${address%:*}:$((10#$requested_port))"
fi

prompt_settings() {
    local key current answer display
    local safe_value='^[A-Za-z0-9_./:@%+=,?&~-]+$'
    printf 'Listen on 127.0.0.1:PORT for local access, or 0.0.0.0:PORT for all IPv4 interfaces.\n' >&8
    printf 'Provider settings support 9router and other OpenAI-compatible endpoints.\n' >&8
    for key in SERVER_ADDRESS CAPTCHA_ENABLED ROUTER_BASE_URL ROUTER_MODEL ROUTER_API_KEY TELEGRAM_BOT_TOKEN TELEGRAM_ALLOWED_USERS TELEGRAM_PROXY_URL; do
        current=$(env_value "$key" "$candidate")
        case "$key" in
            ROUTER_API_KEY|TELEGRAM_BOT_TOKEN|TELEGRAM_PROXY_URL)
                display=unset
                [[ -z $current ]] || display=set
                tty_state=$(stty -g <&8)
                stty -echo <&8
                if [[ $key == TELEGRAM_PROXY_URL ]]; then
                    display="$display, - clears it"
                fi
                printf '%s [%s, Enter keeps it]: ' "$key" "$display" >&8
                IFS= read -r answer <&8 || fail 'Configuration canceled.'
                stty "$tty_state" <&8
                tty_state=""
                printf '\n' >&8 ;;
            *)
                display=$key
                [[ $key != TELEGRAM_ALLOWED_USERS ]] || display="Telegram admin user IDs (positive numbers, comma-separated)"
                printf '%s [%s, Enter keeps it]: ' "$display" "${current:-unset}" >&8
                IFS= read -r answer <&8 || fail 'Configuration canceled.' ;;
        esac
        [[ -n $answer ]] || continue
        case "$key" in
            SERVER_ADDRESS)
                valid_listen_address "$answer" || fail 'Invalid listen address.'
                [[ -z $requested_port ]] || ((10#${answer##*:} == 10#$requested_port)) || fail 'Listen port must match --port.'
                ;;
            CAPTCHA_ENABLED) [[ $answer == true || $answer == false ]] || fail 'Enter true or false.' ;;
            TELEGRAM_PROXY_URL)
                if [[ $answer == - ]]; then
                    answer=""
                else
                    local proxy_url_pattern='^(https?|socks5h?)://([A-Za-z0-9._~%:+-]+@)?([A-Za-z0-9.-]+|\[[A-Fa-f0-9:]+\])(:([0-9]{1,5}))?/?$'
                    [[ $answer =~ $proxy_url_pattern ]] || fail 'Enter an HTTP, HTTPS or SOCKS5 proxy URL (percent-encode credentials).'
                    local proxy_port=${BASH_REMATCH[5]:-}
                    [[ -z $proxy_port ]] || ((10#$proxy_port > 0 && 10#$proxy_port <= 65535)) || fail 'Invalid proxy port.'
                fi ;;
            TELEGRAM_ALLOWED_USERS) valid_ids "$answer" || fail 'Enter comma-separated positive numeric Telegram user IDs.' ;;
            ROUTER_BASE_URL)
                valid_provider_url "$answer" ||
                    fail 'Use HTTPS for remote providers or HTTP for a loopback endpoint.'
                [[ $answer =~ $safe_value || $answer =~ ^http://\[::1\](:[0-9]+)?(/[A-Za-z0-9/._-]*)?$ ]] ||
                    fail 'Unsupported provider URL characters.' ;;
            *) [[ $answer =~ $safe_value ]] || fail "Unsupported characters in $key." ;;
        esac
        set_value "$key" "$answer"
        if $had_config; then
            case "$key" in
                ROUTER_BASE_URL|ROUTER_MODEL|ROUTER_API_KEY|TELEGRAM_ALLOWED_USERS)
                    local revision
                    revision=$(openssl rand -hex 16)
                    set_value "LILI_REV_$key" "$revision" ;;
            esac
        fi
    done
}

tls_domain=""
if $configure || { $interactive && ! $had_config && [[ -z $config_file ]]; }; then
    prompt_settings
    printf 'Enable HTTPS with Certbot? [y/N, Enter keeps current TLS settings]: ' >&8
    IFS= read -r answer <&8 || fail 'Configuration canceled.'
    case "$answer" in
        y|Y|yes|YES)
            command -v certbot >/dev/null || fail 'Install Certbot and rerun setup to enable HTTPS.'
            printf 'Public DNS hostname: ' >&8
            IFS= read -r tls_domain <&8 || fail 'Configuration canceled.'
            [[ $tls_domain =~ ^[a-zA-Z0-9][a-zA-Z0-9.-]*[.][a-zA-Z0-9-]+$ ]] || fail 'Invalid public DNS hostname.'
            printf 'Certbot account email: ' >&8
            IFS= read -r tls_email <&8 || fail 'Configuration canceled.'
            [[ $tls_email =~ ^[^[:space:]@]+@[^[:space:]@]+$ && $tls_email != -* ]] || fail 'Invalid email address.'
            ;;
        ""|n|N|no|NO)
            current_url=$(env_value HOST_URL "$candidate")
            printf 'For Nginx or another reverse proxy, enter the HTTPS address you open in your browser. For an SSH tunnel, use its local address and port.\n' >&8
            printf 'Panel URL [%s, Enter keeps it]: ' "${current_url:-automatic for a loopback listener}" >&8
            IFS= read -r panel_url <&8 || fail 'Configuration canceled.'
            if [[ -n $panel_url ]]; then
                origin_pattern='^https?://([a-zA-Z0-9.-]+|\[[0-9a-fA-F:]+\])(:([0-9]{1,5}))?/?$'
                [[ $panel_url =~ $origin_pattern ]] || fail 'Enter a panel origin such as https://panel.example.com (no path or credentials).'
                panel_port=${BASH_REMATCH[3]:-}
                [[ -z $panel_port ]] || valid_port "$panel_port" || fail 'Invalid panel port.'
                set_value HOST_URL "${panel_url%/}"
            fi ;;
        *) fail 'Choose yes or no for HTTPS.' ;;
    esac
fi
existing_root=false
if [[ -f $unit ]] && grep -Eq '^[[:space:]]*User[[:space:]]*=[[:space:]]*root[[:space:]]*$' "$unit"; then
    existing_root=true
fi
if $interactive && [[ -z $requested_access ]] && { $configure || [[ ! -f $unit ]]; }; then
    current_access=host
    if [[ -f $unit ]] && ! $existing_root; then
        current_access=isolated
        if grep -Fxq '# Lili access: host' "$unit"; then current_access='host (service account)'; fi
    fi
    printf 'Host mode runs Lili and its commands as root. Isolated mode uses a restricted service account.\n' >&8
    printf 'Access mode [%s] (isolated/host, Enter keeps current): ' "$current_access" >&8
    IFS= read -r requested_access <&8 || fail 'Configuration canceled.'
    case "$requested_access" in
        ""|isolated|host) ;;
        *) fail 'Choose isolated or host for the access mode.' ;;
    esac
fi
access_mode=${requested_access:-host}
runtime_user=$service
if [[ -z $requested_access && -f $unit ]]; then
    if $existing_root; then runtime_user=root; else access_mode=isolated; fi
elif [[ $access_mode == host ]]; then
    runtime_user=root
fi
if [[ $(env_value LILI_ACCESS_MODE "$candidate") != "$access_mode" ]]; then
    set_value LILI_ACCESS_MODE "$access_mode" "$candidate"
fi
address=$(env_value SERVER_ADDRESS "$candidate")
address=${address:-127.0.0.1:8085}
valid_listen_address "$address" || fail 'Invalid SERVER_ADDRESS.'
if [[ -n $tls_domain ]]; then
    ((10#${address##*:} >= 1024)) || fail 'Choose an HTTPS port between 1024 and 65535.'
    # A failed first-time certificate setup must not expose an HTTP login.
    if [[ -z $(env_value TLS_CERT_FILE "$candidate") ]]; then
        set_value SERVER_ADDRESS "127.0.0.1:${address##*:}"
    fi
fi
available_port "${address##*:}" || fail "TCP port ${address##*:} is already reserved or in use."
if ! $had_config || $configure; then
    api_key=$(env_value ROUTER_API_KEY "$candidate")
    provider_url=$(env_value ROUTER_BASE_URL "$candidate")
    if [[ -n $api_key ]]; then
        valid_provider_url "${provider_url:-https://api.9router.com/v1}" ||
            fail 'Use HTTPS for remote providers or HTTP for a loopback endpoint.'
    fi
    bot_token=$(env_value TELEGRAM_BOT_TOKEN "$candidate")
    if [[ -n $bot_token ]]; then
        valid_ids "$(env_value TELEGRAM_ALLOWED_USERS "$candidate")" ||
            fail 'A Telegram token requires a comma-separated list of positive numeric admin user IDs.'
        [[ $bot_token =~ ^[1-9][0-9]*:[A-Za-z0-9_-]{20,}$ ]] || fail 'Invalid Telegram bot token format.'
    fi
fi
bot_token=$(env_value TELEGRAM_BOT_TOKEN "$candidate")
signing_key=$(env_value JWT_SECRET "$candidate")
if ! $had_config && [[ -n $config_file ]]; then
    if [[ -z $signing_key ]]; then
        signing_key=$(openssl rand -hex 32)
        set_value JWT_SECRET "$signing_key"
    fi
    (( ${#signing_key} >= 32 )) || fail 'JWT_SECRET must contain at least 32 random bytes.'
fi
while IFS= read -r name; do
    [[ -n $name && $name != "$instance" ]] || continue
    other=$(instance_dir "$name")
    [[ -f $other/.env ]] || continue
    if [[ -n $bot_token && $(env_value TELEGRAM_BOT_TOKEN "$other/.env") == "$bot_token" ]]; then
        fail "Telegram bot token is already assigned to instance $name."
    fi
    if [[ -n $signing_key && $(env_value JWT_SECRET "$other/.env") == "$signing_key" ]]; then
        fail "JWT signing key is already assigned to instance $name."
    fi
done <<< "$names"
# A named instance may import credentials, but its persistent files must stay
# in its dedicated tree. Relative paths resolve against WorkingDirectory.
if [[ $instance == default && -n $(env_value LILI_INSTANCE_NAME "$candidate") &&
      $(env_value LILI_INSTANCE_NAME "$candidate") != default ]]; then
    fail 'LILI_INSTANCE_NAME must match the chosen instance.'
fi
if [[ $instance != default ]]; then
    if [[ $(env_value LILI_INSTANCE_NAME "$candidate") != "$instance" ]]; then
        set_value LILI_INSTANCE_NAME "$instance"
    fi
    if [[ -z $(env_value LILI_DATA_DIR "$candidate") ]]; then
        set_value LILI_DATA_DIR "$data_dir"
    fi
    for key in LILI_DATA_DIR DB_PATH WORKSPACE_DIR; do
        value=$(env_value "$key" "$candidate")
        [[ -n $value ]] || continue
        [[ $value == /* ]] || value="$install_dir/$value"
        resolved=$(realpath -m -- "$value")
        [[ $resolved == "$data_dir" || $resolved == "$data_dir/"* ]] ||
            fail "$key must point inside $data_dir for a named instance."
    done
fi

register_instance
if [[ ! -d $install_dir ]] || ! $known; then
    install -d -m 0755 -o root -g root "$install_dir"
    lock_directory
fi
if account=$(getent passwd "$service"); then
    if [[ $instance != default ]]; then
        [[ $(cut -d: -f6 <<< "$account") == "$data_dir" && $(id -gn "$service") == "$service" ]] ||
            fail "Account $service already exists with a different home or group."
    fi
else
    useradd --system --user-group --home-dir "$data_dir" --shell /sbin/nologin "$service"
fi
data_owner=$runtime_user
if [[ -e $data_dir ]]; then
    [[ -d $data_dir ]] || fail "Unexpected file type for $data_dir."
    data_owner=$(stat -c %U -- "$data_dir")
    [[ $data_owner == root || $data_owner == "$service" ]] || fail "Unexpected owner for $data_dir."
else
    install -d -m 0700 -o "$runtime_user" -g "$runtime_user" "$data_dir"
fi
staged_binary=$(mktemp "$install_dir/.lili-agent.XXXXXXXX")
install -m 0755 "$binary" "$staged_binary"
# Verify the executable before replacing a working installation.
runuser -u "$service" -- "$staged_binary" --help >/dev/null || fail 'The binary could not run on this machine.'

if [[ $data_owner != "$runtime_user" ]]; then
    mounts=$(findmnt -rn -o TARGET) || fail 'Could not inspect mounts before changing data ownership.'
    while IFS= read -r mount; do
        if [[ $mount == "$data_dir" || $mount == "$data_dir/"* ]]; then
            fail "Unmount $mount before changing access mode."
        fi
    done <<< "$mounts"
    if [[ -n $fragment ]]; then systemctl stop "$service.service"; fi
    # Move ownership only for files and directories managed by the previous mode.
    # Leave shared hard links, symlinks and special files alone.
    find -P "$data_dir" -xdev -depth -user "$data_owner" \( -type d -o -type f -links 1 \) \
        -exec chown -h -- "$runtime_user:$runtime_user" {} + || fail 'Could not change Lili data ownership.'
fi

if ! $had_config || ! cmp -s "$config" "$candidate"; then
    if $had_config; then
        recovery=$(mktemp "$install_dir/.env.before-configure.XXXXXXXX")
        cat "$config" > "$recovery"
        printf 'Previous configuration: %s\n' "$recovery"
    fi
    staged_config=$(mktemp "$install_dir/.env.new.XXXXXXXX")
    install -m 0600 "$candidate" "$staged_config"
    mv -fT -- "$staged_config" "$config"
fi

chmod 0600 "$config"

if [[ $access_mode == host ]]; then
    access_settings='NoNewPrivileges=false\nPrivateTmp=false\nProtectSystem=false\nProtectHome=false'
else
    access_settings='NoNewPrivileges=true\nPrivateTmp=true\nProtectSystem=strict\nProtectHome=true'
fi

cat > "$tmp_dir/lili-agent.service" <<UNIT
[Unit]
Description=Lili Agent ($instance)
Wants=network-online.target
After=network-online.target

[Service]
Type=simple
User=$runtime_user
Group=$runtime_user
WorkingDirectory=$install_dir
EnvironmentFile=$config
ExecStart=$target serve
Restart=on-failure
RestartSec=5
UMask=0077
# Lili access: $access_mode
$(printf '%b' "$access_settings")
ReadWritePaths=$install_dir

[Install]
WantedBy=multi-user.target
UNIT

if cmp -s "$staged_binary" "$target"; then
    rm -f -- "$staged_binary"
else
    if [[ -f $target ]]; then
        previous=$(mktemp "$install_dir/.previous-binary.XXXXXXXX")
        install -m 0755 "$target" "$previous"
        mv -fT -- "$previous" "$install_dir/lili-agent.previous"
    fi
    mv -fT -- "$staged_binary" "$target"
fi
staged_binary=""
if [[ ! -e $unit && ! -L $unit ]]; then
    install -m 0644 "$tmp_dir/lili-agent.service" "$unit"
elif [[ -n $requested_access ]]; then
    staged_unit=$(mktemp "$install_dir/.service.XXXXXXXX")
    awk -v mode="$access_mode" -v account="$runtime_user" -v settings="$access_settings" '
        /^[[:space:]]*\[Service\][[:space:]]*$/ {
            in_service = 1
            if (!written) {
                print
                print "# Lili access: " mode
                print "User=" account
                print "Group=" account
                print settings
                written = 1
                next
            }
        }
        /^[[:space:]]*\[/ && !/^[[:space:]]*\[Service\][[:space:]]*$/ { in_service = 0 }
        in_service && /^[[:space:]]*(User|Group|NoNewPrivileges|PrivateTmp|ProtectSystem|ProtectHome)[[:space:]]*=/ { next }
        in_service && /^# Lili access:/ { next }
        { print }
        END { if (!written) exit 1 }
    ' "$unit" > "$staged_unit" || fail 'Could not update the service access mode.'
    if ! cmp -s "$staged_unit" "$unit"; then
        chmod 0644 "$staged_unit"
        mv -fT -- "$staged_unit" "$unit"
        staged_unit=""
    fi
fi
systemctl daemon-reload
systemctl enable "$unit"
if [[ -n $tls_domain ]]; then
    install_lock_held=true configure_https --instance "$instance" "$tls_domain" "$tls_email" "${address##*:}" "${address%:*}"
elif ! systemctl restart "$service.service"; then
    fail "The service could not restart. See journalctl -u $service."
fi
for attempt in 1 2 3 4; do
    sleep 1
    if ! systemctl is-active --quiet "$service.service"; then
        fail "The service exited during startup. See journalctl -u $service."
    fi
done

printf '\nLili Agent installed in %s\n' "$install_dir"
printf 'Initial credentials and configuration: %s\n' "$config"
printf 'Configured address: %s\n' "$(env_value SERVER_ADDRESS "$config")"
printf 'Logs: sudo journalctl -u %s -f\n' "$service"
