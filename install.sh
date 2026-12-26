#!/usr/bin/env bash
set -Eeuo pipefail
umask 077

# Parse the complete installer before running a piped download.
{

config_dir=/etc/egressguard
state_dir=/var/lib/egressguard
backup_dir=/var/lib/egressguard-updates
binary=/usr/local/bin/egressguard
manager=/usr/local/lib/egressguard/install.sh
unit_dir=/etc/systemd/system
metadata=$config_dir/release.conf

die() { printf '%s\n' "$*" >&2; exit 1; }
usage() {
    cat <<'HELP'
Usage:
  sudo egressguard install
  sudo egressguard install --node [--ip=HOST] [--port=PORT] [--key=KEY] [--https]
  sudo bash install.sh install [--node] [--repo OWNER/REPO] [--version vX.Y.Z] [--local|--public]
  sudo egressguard update [--version vX.Y.Z]
  sudo egressguard uninstall [--yes]

Defaults to the latest stable release and central mode. Node mode prompts for missing connection settings.
The updater keeps the current settings and rolls back if the new service fails readiness.
Central installs use HTTP on port 8787 by default. Use --public to request HTTPS or --local for loopback.
Uninstall stops the service and archives its configuration and data.
HELP
}
valid_repo() { [[ $1 =~ ^[a-zA-Z0-9][a-zA-Z0-9-]*/[a-zA-Z0-9_.-]+$ && $1 != */. && $1 != */.. ]]; }
valid_version() { [[ $1 =~ ^v[0-9]+\.[0-9]+\.[0-9]+([+-][A-Za-z0-9.+-]+)?$ ]]; }

action=${1:-install}
case "$action" in
    install|update|uninstall) if (($#)); then shift; fi ;;
    -h|--help|help) usage; exit 0 ;;
    *) die 'Use install, update or uninstall. See --help.' ;;
esac
repo='' mode='' requested=latest access='' confirmed=0
node_ip='' node_port='' supplied_key='' node_https=0
while (($#)); do
    case "$1" in
        --repo|--mode|--version)
            (($# >= 2)) || die "Missing argument for $1."
            case "$1" in
                --repo) repo=$2 ;;
                --mode) mode=$2 ;;
                --version) requested=$2 ;;
            esac
            shift 2 ;;
        --node)
            [[ -z $mode || $mode == node ]] || die 'Conflicting install modes.'
            mode=node
            shift
            ;;
        --ip=*|--port=*|--key=*|--ip|--port|--key)
            option=${1%%=*}
            if [[ $1 == *=* ]]; then
                value=${1#*=}
                shift
            else
                (($# >= 2)) || die "Missing argument for $1."
                value=$2
                shift 2
            fi
            case "$option" in
                --ip) node_ip=$value ;;
                --port) node_port=$value ;;
                --key) supplied_key=$value ;;
            esac
            ;;
        --https) node_https=1; shift ;;
        --public|--local)
            [[ -z $access || $access == "${1#--}" ]] || die 'Choose either --public or --local.'
            access=${1#--}
            shift
            ;;
        --yes) confirmed=1; shift ;;
        --help|-h) usage; exit 0 ;;
        *) die "Unknown option: $1" ;;
    esac
done
[[ $EUID -eq 0 ]] || die 'Run with sudo.'
[[ $(uname -s) == Linux ]] || die 'Installation requires Linux and systemd.'
ensure_install_tools() {
    local command
    local packages=()
    command -v curl >/dev/null || packages+=(curl)
    command -v nft >/dev/null || packages+=(nftables)
    command -v flock >/dev/null || packages+=(util-linux)
    command -v sha256sum >/dev/null || packages+=(coreutils)
    if ((${#packages[@]})); then
        printf 'Installing missing packages: %s\n' "${packages[*]}"
        if command -v apt-get >/dev/null; then
            apt-get update
            DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends "${packages[@]}"
        elif command -v dnf >/dev/null; then
            dnf install -y "${packages[@]}"
        else
            die "Install these prerequisites first: ${packages[*]}"
        fi
    fi
    for command in curl nft flock sha256sum; do
        command -v "$command" >/dev/null || die "Missing prerequisite: $command."
    done
}

read_setting() {
    local variable=$1 label=$2 silent=${3:-0}
    local options=(-r)
    ((silent)) && options+=(-s)
    if [[ -z ${BASH_SOURCE[0]:-} ]]; then
        printf '%s' "$label" >&2
        read "${options[@]}" "$variable" </dev/tty || die "Missing setting: $label"
    else
        read "${options[@]}" -p "$label" "$variable" || die "Missing setting: $label"
    fi
    if ((silent)); then printf '\n' >&2; fi
}

write_node_settings() {
    local central_url node_key poll scheme
    central_url=${EGRESSGUARD_CENTRAL_URL:-}
    node_key=${supplied_key:-${EGRESSGUARD_NODE_KEY:-}}
    poll=${EGRESSGUARD_POLL:-30s}
    if [[ -z $central_url || -n $node_ip || -n $node_port || $node_https == 1 ]]; then
        if [[ -z $node_ip ]]; then read_setting node_ip 'Central server IP or hostname: '; fi
        if [[ -z $node_port ]]; then read_setting node_port 'Central server port [8787]: '; fi
        node_port=${node_port:-8787}
        [[ $node_port =~ ^[0-9]{1,5}$ ]] && ((10#$node_port > 0 && 10#$node_port <= 65535)) || die 'Invalid central port.'
        node_port=$((10#$node_port))
        node_ip=${node_ip#\[}
        node_ip=${node_ip%\]}
        if [[ $node_ip == *:* ]]; then
            [[ $node_ip =~ ^[0-9A-Fa-f:.]+$ ]] || die 'Invalid central IPv6 address.'
            node_ip="[$node_ip]"
        else
            [[ $node_ip =~ ^[a-zA-Z0-9][a-zA-Z0-9.-]*$ ]] || die 'Invalid central IP or hostname.'
        fi
        scheme=http
        (( !node_https )) || scheme=https
        central_url="$scheme://$node_ip:$node_port"
    fi
    if [[ -z $node_key ]]; then read_setting node_key 'Node API key: ' 1; fi
    [[ $central_url == http://* || $central_url == https://* ]] || die 'Enter a central HTTP or HTTPS URL.'
    [[ ! $central_url =~ [[:space:][:cntrl:]] && $central_url != *'"'* && $central_url != *"'"* && $central_url != *'\'* ]] ||
        die 'Enter a central URL without spaces, quotes or backslashes.'
    [[ $node_key =~ ^[a-fA-F0-9]{64}$ ]] || die 'Invalid node key.'
    [[ $poll =~ ^[0-9]+[smh]$ ]] || die 'Use a polling interval such as 30s or 2m.'
    printf 'EGRESSGUARD_CENTRAL_URL=%s\nEGRESSGUARD_NODE_KEY=%s\nEGRESSGUARD_POLL=%s\n' \
        "$central_url" "$node_key" "$poll" > "$1"
}

configure_installed_node() (
    local settings=$config_dir/node.env
    staging=$(mktemp -d)
    trap 'rm -rf -- "$staging"' EXIT
    [[ -f $settings && -f $unit_dir/egressguard-node.service ]] || die 'Managed node settings are incomplete.'
    write_node_settings "$staging/node.env"
    local central_url node_key
    central_url=$(sed -n 's/^EGRESSGUARD_CENTRAL_URL=//p' "$staging/node.env")
    node_key=$(sed -n 's/^EGRESSGUARD_NODE_KEY=//p' "$staging/node.env")
    # Keep the bearer key out of the curl command line.
    if ! printf 'header = "Authorization: Bearer %s"\n' "$node_key" | curl -fsS --noproxy '*' \
        --connect-timeout 8 --max-time 15 --head --output /dev/null --config - \
        -- "${central_url%/}/v1/snapshot"; then
        die 'Central rejected the node connection. Existing settings were preserved.'
    fi
    if ! cmp -s "$settings" "$staging/node.env"; then
        cp -- "$settings" "$staging/original.env"
        atomic_install "$staging/node.env" "$settings" 0600 || die 'Could not save node settings.'
        if ! systemctl restart egressguard-node.service; then
            atomic_install "$staging/original.env" "$settings" 0600 &&
                systemctl restart egressguard-node.service || die 'Restart failed and the prior settings could not be restored.'
            die 'Restart failed; restored the previous node settings.'
        fi
    else
        systemctl start egressguard-node.service
    fi
    printf 'EgressGuard node is configured.\n'
)

command -v systemctl >/dev/null || die 'Installation requires systemd.'
if [[ $action == install ]]; then
    ensure_install_tools
elif [[ $action == update ]]; then
    for dependency in curl nft flock sha256sum; do
        command -v "$dependency" >/dev/null || die "Missing prerequisite: $dependency."
    done
else
    command -v nft >/dev/null && command -v flock >/dev/null || die 'Uninstall requires nft and flock.'
fi
if [[ $action != install && ( -n $node_ip || -n $node_port || -n $supplied_key || $node_https == 1 ) ]]; then
    die 'Node connection options are only available with install --node.'
fi
exec 9>/run/lock/egressguard-release.lock
flock -n 9 || die 'Another EgressGuard maintenance operation is running.'

archive_directory() {
    local source=$1 archived
    archived=$(mktemp -d "$source.backup.XXXXXX") || return
    if ! mv -- "$source" "$archived/"; then
        rmdir -- "$archived"
        return 1
    fi
    printf 'Backup saved at: %s/%s\n' "$archived" "${source##*/}"
}

uninstall_managed() {
    local name value installed_mode='' tables service
    [[ -f $metadata ]] || die 'No managed EgressGuard installation was found.'
    while IFS='=' read -r name value; do
        if [[ $name == mode ]]; then installed_mode=$value; fi
    done < "$metadata"
    [[ $installed_mode == central || $installed_mode == node ]] || die 'Invalid installation mode in release metadata.'
    if ((!confirmed)); then
        [[ -t 0 ]] || die 'Run interactively or pass --yes to uninstall EgressGuard and archive its data.'
        read -r -p 'Uninstall EgressGuard and archive its configuration and data? [y/N] ' response || return 1
        if [[ $response != [yY] && $response != [yY][eE][sS] ]]; then
            printf 'Uninstall cancelled.\n'
            return
        fi
    fi

    local units=()
    if [[ $installed_mode == central ]]; then
        units+=(egressguard-https-renew.timer egressguard-https-renew.service)
    fi
    units+=("egressguard-$installed_mode.service")
    for service in "${units[@]}"; do
        if [[ -f $unit_dir/$service ]]; then
            systemctl stop "$service"
            if [[ $service != egressguard-https-renew.service ]]; then
                systemctl disable "$service"
            fi
        fi
    done

    tables=$(nft list tables)
    if grep -Fxq 'table inet egressguard' <<< "$tables"; then
        nft delete table inet egressguard
    fi

    if [[ -d $state_dir ]]; then
        archive_directory "$state_dir"
    fi
    for service in "${units[@]}"; do
        rm -f -- "$unit_dir/$service"
    done
    systemctl daemon-reload
    rm -rf -- "${manager%/*}/certbot"
    archive_directory "$config_dir"
    rm -f -- "$binary" "$manager"
    printf 'EgressGuard was uninstalled. Existing release backups were kept.\n'
}

if [[ $action == uninstall ]]; then
    [[ -z $repo && -z $mode && -z $access && $requested == latest ]] || die 'Use uninstall [--yes].'
    uninstall_managed
    exit 0
fi
(( !confirmed )) || die '--yes is only for uninstall.'
[[ -z $access || $action == install ]] || die 'Access options apply only to install.'
case "$(uname -m)" in
    x86_64) arch=amd64 ;;
    aarch64|arm64) arch=arm64 ;;
    *) die "Unsupported architecture: $(uname -m)." ;;
esac

current='' saved_repo='' saved_mode='' existing_node=0
if [[ $action == update ]]; then
    [[ -z $repo && -z $mode ]] || die 'Updates use the repository and mode recorded at installation.'
    [[ -f $metadata ]] || die 'Managed installation metadata is missing.'
    while IFS='=' read -r name value; do
        case "$name" in
            repo) saved_repo=$value ;;
            mode) saved_mode=$value ;;
            version) current=$value ;;
        esac
    done < "$metadata"
    repo=$saved_repo
    mode=$saved_mode
    valid_version "$current" || die 'Invalid installed version metadata.'
elif [[ -f $metadata && $mode == node ]] && grep -Fxq 'mode=node' "$metadata"; then
    existing_node=1
elif [[ -e $metadata || -e $binary || -e $manager || -e $state_dir ||
        -e "$unit_dir/egressguard-central.service" || -e "$unit_dir/egressguard-node.service" ]]; then
    die 'An EgressGuard installation or state directory already exists. Use update for a managed installation.'
fi
repo=${repo:-xraytools/EgressGuard}
valid_repo "$repo" || die 'Pass --repo OWNER/REPO for the EgressGuard GitHub repository.'
mode=${mode:-central}
[[ $mode == central || $mode == node ]] || die 'Mode must be central or node.'
[[ -z $access || $mode == central ]] || die 'Access options apply only to central mode.'
if [[ $mode == central && ( -n $node_ip || -n $node_port || -n $supplied_key || $node_https == 1 ) ]]; then
    die 'Use --node with node connection options.'
fi
[[ $requested == latest ]] || valid_version "$requested" || die 'Version must look like v1.2.3.'
unit="egressguard-$mode.service"
unit_path="$unit_dir/$unit"
env_path="$config_dir/$mode.env"
if [[ $action == update ]]; then
    [[ -f $binary && -f $manager && -f $unit_path && -f $env_path ]] || die 'Managed installation files are incomplete.'
elif [[ -e $env_path && $existing_node == 0 ]]; then
    die "Existing EgressGuard settings at $env_path."
fi

atomic_install() {
    local source=$1 destination=$2 permissions=$3 staged
    staged=$(mktemp "${destination}.XXXXXX")
    if ! install -m "$permissions" "$source" "$staged" || ! mv -f -- "$staged" "$destination"; then
        rm -f -- "$staged"
        return 1
    fi
}
if ((existing_node)); then
    configure_installed_node
    exit 0
fi

work=$(mktemp -d)
backup='' changed=0 stopped=0 db_backed_up=0 started=0 enable_attempted=0 owned_table=0
restore_release() {
    local name
    if ((changed)); then
        atomic_install "$backup/egressguard" "$binary" 0755 &&
            atomic_install "$backup/install.sh" "$manager" 0755 &&
            atomic_install "$backup/$unit" "$unit_path" 0644 &&
            systemctl daemon-reload || return 1
    fi
    if ((db_backed_up)); then
        local files=(policy.sqlite)
        if [[ $mode == central ]]; then files=(central.sqlite central.sqlite-wal central.sqlite-shm central.sqlite-journal); fi
        for name in "${files[@]}"; do
            if [[ -f "$backup/state/$name" ]]; then
                atomic_install "$backup/state/$name" "$state_dir/$name" 0600 || return 1
            else
                rm -f -- "$state_dir/$name" || return 1
            fi
        done
    fi
    systemctl start "$unit" && systemctl is-active --quiet "$unit"
}
cleanup() {
    local result=$?
    trap - EXIT INT TERM
    if ((result != 0 && (changed || stopped))); then
        printf 'Operation failed. Restoring previous installation. Backup: %s\n' "${backup:-none}" >&2
        if ((started)) && ! systemctl stop "$unit"; then
            printf 'Rollback incomplete. Could not stop %s.\n' "$unit" >&2
        elif [[ $action == update ]]; then
            if ! restore_release; then
                printf 'Rollback incomplete. Inspect %s and journalctl -u %s.\n' "$backup" "$unit" >&2
            fi
        else
            if ((enable_attempted)); then systemctl disable "$unit" || true; fi
            rm -f -- "$binary" "$manager" "$unit_path" "$env_path"
            systemctl daemon-reload || true
            if ((owned_table)) && nft list table inet egressguard >/dev/null 2>&1; then
                nft delete table inet egressguard || printf 'Could not remove the failed installation firewall table.\n' >&2
            fi
            if [[ -d $state_dir ]]; then
                install -d -m 0700 "$backup_dir"
                backup=$(mktemp -d "$backup_dir/failed-install.XXXXXX")
                if mv -- "$state_dir" "$backup/state"; then
                    printf 'State from the failed installation: %s/state\n' "$backup" >&2
                else
                    printf 'Could not move failed installation state at %s.\n' "$state_dir" >&2
                fi
            fi
        fi
    fi
    rm -rf -- "$work"
    exit "$result"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
download() {
    curl -fsSL --proto '=https' --proto-redir '=https' --retry 2 --connect-timeout 10 --max-time 120 "$1" -o "$2"
}

target=$requested
if [[ $target == latest ]]; then
    download "https://api.github.com/repos/$repo/releases/latest" "$work/release.json"
    target=$(sed -nE 's/^[[:space:]]*"tag_name"[[:space:]]*:[[:space:]]*"([^"]+)".*/\1/p' "$work/release.json")
    valid_version "$target" || die 'Could not determine the latest release tag.'
fi
if [[ $target == "$current" && $("$binary" --version) == "$target" ]]; then
    printf 'EgressGuard %s is already installed.\n' "$target"
    exit 0
fi
printf 'Downloading EgressGuard %s for Linux %s.\n' "$target" "$arch"
release="https://github.com/$repo/releases/download/$target"
asset="egressguard-linux-$arch"
download "$release/SHA256SUMS" "$work/SHA256SUMS"
download_asset() {
    local name=$1 expected
    expected=$(awk -v name="$name" '$2==name { print $1 }' "$work/SHA256SUMS")
    [[ $expected =~ ^[a-fA-F0-9]{64}$ ]] || die "Invalid or missing checksum for $name."
    download "$release/$name" "$work/$name"
    (cd "$work" && printf '%s  %s\n' "$expected" "$name" | sha256sum -c -)
}

download_asset "$asset"
download_asset install.sh
chmod 0755 "$work/$asset"
[[ $("$work/$asset" --version) == "$target" ]] || die 'Binary version does not match the release.'

# Older releases ship a separately verified unit and lack the extraction command.
if awk -v name="$unit" '$2==name { found=1 } END { exit !found }' "$work/SHA256SUMS"; then
    download_asset "$unit"
else
    "$work/$asset" service-unit "$mode" > "$work/$unit" || die "Could not extract the $mode service unit."
    [[ -s $work/$unit ]] || die "The embedded $mode service unit is empty."
fi

public=0
if [[ $action == install ]]; then
    if [[ $mode == central ]]; then
        listen=${EGRESSGUARD_LISTEN:-}
        cert=${EGRESSGUARD_TLS_CERT:-}
        key_file=${EGRESSGUARD_TLS_KEY:-}
        if [[ $access == public ]]; then
            [[ -z $listen && -z $cert && -z $key_file ]] || die 'Use --public without custom listen or TLS settings.'
            public=1
        fi
        if [[ -z $listen ]]; then
            if [[ $access == local || $access == public ]]; then
                listen=127.0.0.1:8787
            else
                listen='[::]:8787'
            fi
        fi
        if [[ $access == local && $listen != 127.0.0.1:* && $listen != '[::1]:'* && $listen != localhost:* ]]; then
            die 'Use a loopback listener with --local.'
        fi
        [[ $listen =~ ^[a-zA-Z0-9.:-]+:[0-9]+$ || $listen =~ ^\[[a-fA-F0-9:]+\]:[0-9]+$ ]] || die 'Invalid listen address.'
        if [[ -n $cert || -n $key_file ]]; then
            if [[ -z $cert ]]; then read -r -p 'TLS fullchain path: ' cert || die 'Missing certificate.'; fi
            if [[ -z $key_file ]]; then read -r -p 'TLS private key path: ' key_file || die 'Missing private key.'; fi
            [[ $cert =~ ^/[a-zA-Z0-9/._-]+$ && $key_file =~ ^/[a-zA-Z0-9/._-]+$ && -r $cert && -r $key_file ]] ||
                die 'Use readable absolute TLS file paths without spaces.'
        fi
        printf 'EGRESSGUARD_LISTEN=%s\nEGRESSGUARD_TLS_CERT=%s\nEGRESSGUARD_TLS_KEY=%s\n' \
            "$listen" "$cert" "$key_file" > "$work/service.env"
    else
        write_node_settings "$work/service.env"
    fi
    install -d -m 0700 "$config_dir"
    install -d -m 0755 "$(dirname "$manager")"
    tables=$(nft list tables)
    if ! grep -Fxq 'table inet egressguard' <<< "$tables"; then owned_table=1; fi
else
    install -d -m 0700 "$backup_dir"
    backup=$(mktemp -d "$backup_dir/${current}.XXXXXX")
    install -d -m 0700 "$backup/state"
    cp -a -- "$binary" "$backup/egressguard"
    cp -a -- "$manager" "$backup/install.sh"
    cp -a -- "$unit_path" "$backup/$unit"
    systemctl stop "$unit"
    stopped=1
    if [[ $mode == central ]]; then
        for name in central.sqlite central.sqlite-wal central.sqlite-shm central.sqlite-journal; do
            if [[ -f "$state_dir/$name" ]]; then cp -a -- "$state_dir/$name" "$backup/state/"; fi
        done
        db_backed_up=1
    else
        if [[ -f "$state_dir/policy.sqlite" ]]; then cp -a -- "$state_dir/policy.sqlite" "$backup/state/"; fi
        db_backed_up=1
    fi
fi

changed=1
if [[ $action == install ]]; then atomic_install "$work/service.env" "$env_path" 0600; fi
atomic_install "$work/$asset" "$binary" 0755
atomic_install "$work/install.sh" "$manager" 0755
atomic_install "$work/$unit" "$unit_path" 0644
systemctl daemon-reload
started=1
systemctl start "$unit"
systemctl is-active --quiet "$unit"
if [[ $action == install ]]; then
    enable_attempted=1
    systemctl enable "$unit"
fi
printf 'repo=%s\nmode=%s\nversion=%s\n' "$repo" "$mode" "$target" > "$work/release.conf"
atomic_install "$work/release.conf" "$metadata" 0600
changed=0 stopped=0
printf 'EgressGuard %s is running in %s mode.\n' "$target" "$mode"
if [[ -n $backup ]]; then printf 'Previous release backup: %s\n' "$backup"; fi
if [[ $action == install && $mode == central ]]; then
    if ((public)); then
        flock -u 9
        exec 9>&-
        if ! "$binary" enable-https; then
            die 'Central was installed locally, but public HTTPS could not be enabled. Check the error and retry sudo egressguard enable-https.'
        fi
    fi
    printf 'Generate a dashboard sign-in code with: sudo egressguard login\n'
fi
}
