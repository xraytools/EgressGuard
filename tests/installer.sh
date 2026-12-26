#!/usr/bin/env bash
set -euo pipefail

project=$(cd "$(dirname "$0")/.." && pwd)
scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
export FIXTURE=$scratch
mkdir -p "$scratch"/{stubs,releases,etc/systemd/system,usr/local/bin,usr/local/lib,var/lib,run/lock}
export PATH="$scratch/stubs:$PATH"

# Keep the entire fixture outside the real system and allow ordinary CI users to run it.
sed -e 's/\[\[ \$EUID -eq 0 \]\]/[ 1 -eq 1 ]/' \
    -e "s|=/etc/|=$scratch/etc/|" \
    -e "s|=/var/lib/|=$scratch/var/lib/|" \
    -e "s|=/usr/local/|=$scratch/usr/local/|" \
    -e "s|9>/run/lock/|9>$scratch/run/lock/|" \
    "$project/install.sh" > "$scratch/installer"

cat > "$scratch/stubs/uname" <<'STUB'
#!/usr/bin/env bash
case "$1" in -s) echo Linux;; -m) echo x86_64;; esac
STUB
cat > "$scratch/stubs/flock" <<'STUB'
#!/usr/bin/env bash
exit 0
STUB
cat > "$scratch/stubs/nft" <<'STUB'
#!/usr/bin/env bash
case "$*" in
    "list tables")
        printf '%s\n' 'table inet unrelated'
        if [[ -f $FIXTURE/egressguard-table ]]; then
            printf '%s\n' 'table inet egressguard'
        fi
        ;;
    "delete table inet egressguard")
        printf '%s\n' "$*" >> "$FIXTURE/nft.log"
        rm -f -- "$FIXTURE/egressguard-table"
        ;;
    *) exit 1 ;;
esac
STUB
cat > "$scratch/stubs/curl" <<'STUB'
#!/usr/bin/env bash
set -eu
if [[ " $* " == *' --head '* ]]; then
    cat >/dev/null
    exit "${FAIL_PAIR:-0}"
fi
while (($#)); do
    case "$1" in
        https://*) url=$1; shift ;;
        -o) output=$2; shift 2 ;;
        --proto|--proto-redir|--retry|--connect-timeout|--max-time) shift 2 ;;
        *) shift ;;
    esac
done
case "$url" in
    */releases/latest) printf '{\n  "tag_name": "v1.0.0"\n}\n' > "$output" ;;
    */releases/download/*) cp "$FIXTURE/releases/${url#*/download/}" "$output" ;;
    *) exit 1 ;;
esac
STUB
cat > "$scratch/stubs/systemctl" <<'STUB'
#!/usr/bin/env bash
set -eu
printf '%s\n' "$*" >> "$FIXTURE/systemctl.log"
case "$1" in
    start|restart)
        version=$("$FIXTURE/usr/local/bin/egressguard" --version)
        state=$FIXTURE/var/lib/egressguard
        mkdir -p "$state"
        if [[ $version == v1.2.0 ]]; then
            printf 'failed migration\n' > "$state/central.sqlite"
            touch "$state/central.sqlite-wal"
            exit 1
        fi
        if [[ ! -f "$state/central.sqlite" ]]; then printf 'original data\n' > "$state/central.sqlite"; fi
        touch "$FIXTURE/active" ;;
    stop) rm -f "$FIXTURE/active" ;;
    is-active) [[ -f "$FIXTURE/active" ]] ;;
    enable|disable|daemon-reload) : ;;
    *) exit 1 ;;
esac
STUB
chmod +x "$scratch/stubs/"*

make_release() {
    local tag=$1 dir
    dir="$scratch/releases/$tag"
    mkdir "$dir"
    printf '#!/usr/bin/env bash\nif [[ $1 == --version ]]; then printf "%%s\\n" %q; fi\n' "$tag" > "$dir/egressguard-linux-amd64"
    cat >> "$dir/egressguard-linux-amd64" <<'STUB'
if [[ ${1:-} == enable-https ]]; then
    touch "$FIXTURE/public-called"
    exit "${FAIL_PUBLIC:-0}"
fi
STUB
    if [[ $tag != v1.0.0 ]]; then
        for mode in central node; do
            printf 'if [[ $1 == service-unit && $2 == %s ]]; then cat <<\047UNIT\047\n' "$mode" >> "$dir/egressguard-linux-amd64"
            cat "$project/deploy/egressguard-$mode.service" >> "$dir/egressguard-linux-amd64"
            if [[ $tag == v1.2.0 ]]; then
                printf '# failing release unit\n' >> "$dir/egressguard-linux-amd64"
            fi
            printf 'UNIT\nfi\n' >> "$dir/egressguard-linux-amd64"
        done
    fi
    cp "$scratch/installer" "$dir/install.sh"
    if [[ $tag == v1.0.0 ]]; then
        cp "$project/deploy/egressguard-central.service" "$project/deploy/egressguard-node.service" "$dir/"
    fi
    (
        cd "$dir"
        files=(egressguard-linux-amd64 install.sh)
        if [[ $tag == v1.0.0 ]]; then files+=(egressguard-central.service egressguard-node.service); fi
        sha256sum "${files[@]}" > SHA256SUMS
    )
}
for tag in v1.0.0 v1.1.0 v1.2.0 v1.3.0; do make_release "$tag"; done

env EGRESSGUARD_LISTEN=127.0.0.1:8787 bash "$scratch/installer" install --repo fixture/EgressGuard --mode central > "$scratch/install.log"
metadata="$scratch/etc/egressguard/release.conf"
environment="$scratch/etc/egressguard/central.env"
installed_manager="$scratch/usr/local/lib/egressguard/install.sh"
grep -Fxq 'version=v1.0.0' "$metadata"
cp "$environment" "$scratch/saved-env"
bash "$installed_manager" update --version v1.1.0
grep -Fxq 'version=v1.1.0' "$metadata"
cmp "$project/deploy/egressguard-central.service" "$scratch/etc/systemd/system/egressguard-central.service"
cmp "$environment" "$scratch/saved-env"

if bash "$installed_manager" update --version v1.2.0; then
    echo 'Failed update unexpectedly succeeded.' >&2
    exit 1
fi
grep -Fxq 'version=v1.1.0' "$metadata"
test "$("$scratch/usr/local/bin/egressguard" --version)" = v1.1.0
grep -Fxq 'original data' "$scratch/var/lib/egressguard/central.sqlite"
test ! -e "$scratch/var/lib/egressguard/central.sqlite-wal"
cmp "$project/deploy/egressguard-central.service" "$scratch/etc/systemd/system/egressguard-central.service"
test -f "$scratch/active"
cmp "$environment" "$scratch/saved-env"

printf 'tampered\n' >> "$scratch/releases/v1.3.0/egressguard-linux-amd64"
cp "$scratch/systemctl.log" "$scratch/before-tamper.log"
if bash "$installed_manager" update --version v1.3.0; then
    echo 'A mismatched checksum was accepted.' >&2
    exit 1
fi
cmp "$scratch/systemctl.log" "$scratch/before-tamper.log"
rm -f -- "$metadata" "$environment" "$installed_manager" "$scratch/usr/local/bin/egressguard" \
    "$scratch/etc/systemd/system/egressguard-central.service" "$scratch/active"
rm -rf -- "$scratch/var/lib/egressguard"
env FAIL_PUBLIC=1 bash -c "$(cat "$scratch/installer")" @ install --repo fixture/EgressGuard
test ! -e "$scratch/public-called"
test -f "$scratch/active"
grep -Fxq 'version=v1.0.0' "$metadata"
grep -Fxq 'EGRESSGUARD_LISTEN=[::]:8787' "$environment"
grep -Fxq 'EGRESSGUARD_TLS_CERT=' "$environment"
grep -Fxq 'EGRESSGUARD_TLS_KEY=' "$environment"
touch "$scratch/egressguard-table"
touch "$scratch/etc/systemd/system/egressguard-https-renew.timer"
touch "$scratch/etc/systemd/system/egressguard-https-renew.service"
mkdir -p "$scratch/usr/local/lib/egressguard/certbot"
if bash "$installed_manager" uninstall </dev/null; then
    echo 'Uninstall ran without confirmation.' >&2
    exit 1
fi
test -f "$scratch/active"
test -f "$environment"
bash "$installed_manager" uninstall --yes > "$scratch/uninstall.log"
grep -Fxq 'delete table inet egressguard' "$scratch/nft.log"
grep -Fxq 'stop egressguard-https-renew.timer' "$scratch/systemctl.log"
grep -Fxq 'stop egressguard-https-renew.service' "$scratch/systemctl.log"
grep -Fxq 'stop egressguard-central.service' "$scratch/systemctl.log"
test ! -e "$scratch/usr/local/bin/egressguard"
test ! -e "$installed_manager"
test ! -e "$scratch/usr/local/lib/egressguard/certbot"
test ! -e "$scratch/etc/egressguard"
test ! -e "$scratch/var/lib/egressguard"
test ! -e "$scratch/active"
test ! -e "$scratch/etc/systemd/system/egressguard-central.service"
grep -hFxq 'version=v1.0.0' "$scratch"/etc/egressguard.backup.*/egressguard/release.conf
grep -hFxq 'original data' "$scratch"/var/lib/egressguard.backup.*/egressguard/central.sqlite
rm -f -- "$scratch/public-called"
bash "$scratch/installer" install --repo fixture/EgressGuard --local
test ! -e "$scratch/public-called"
test -f "$scratch/active"
grep -Fxq 'EGRESSGUARD_LISTEN=127.0.0.1:8787' "$environment"
bash "$installed_manager" uninstall --yes > "$scratch/second-uninstall.log"
if env FAIL_PUBLIC=1 bash "$scratch/installer" install --repo fixture/EgressGuard --mode central --public; then
    echo 'Explicit HTTPS setup failure was incorrectly reported as a successful install.' >&2
    exit 1
fi
test -f "$scratch/public-called"
test -f "$scratch/active"
grep -Fxq 'EGRESSGUARD_LISTEN=127.0.0.1:8787' "$environment"
bash "$installed_manager" uninstall --yes > /dev/null
key=$(printf 'a%.0s' {1..64})
printf '\n' | bash "$scratch/installer" install --repo fixture/EgressGuard --version v1.1.0 --node --ip=192.0.2.9 --key="$key"
node_env="$scratch/etc/egressguard/node.env"
cmp "$project/deploy/egressguard-node.service" "$scratch/etc/systemd/system/egressguard-node.service"
grep -Fxq 'EGRESSGUARD_CENTRAL_URL=http://192.0.2.9:8787' "$node_env"
grep -Fxq "EGRESSGUARD_NODE_KEY=$key" "$node_env"
bash "$installed_manager" install --node --ip=2001:db8::1 --port=9443 --key="$key" --https
grep -Fxq 'EGRESSGUARD_CENTRAL_URL=https://[2001:db8::1]:9443' "$node_env"
grep -Fxq 'restart egressguard-node.service' "$scratch/systemctl.log"
cp "$node_env" "$scratch/node-before-failed-pair"
if env FAIL_PAIR=22 bash "$installed_manager" install --node --ip=192.0.2.9 --port=8080 --key="$key"; then
    echo 'Node reconfiguration accepted rejected credentials.' >&2
    exit 1
fi
cmp "$node_env" "$scratch/node-before-failed-pair"
printf '%s\n' 'Installer fixture passed: central default, HTTP node onboarding, re-pairing, update, rollback, and uninstall.'
