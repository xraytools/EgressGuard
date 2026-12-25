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
if [[ $* == 'list tables' ]]; then exit 0; fi
exit 1
STUB
cat > "$scratch/stubs/curl" <<'STUB'
#!/usr/bin/env bash
set -eu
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
    start)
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
    printf '#!/usr/bin/env bash\nprintf "%%s\\n" %q\n' "$tag" > "$dir/egressguard-linux-amd64"
    cp "$scratch/installer" "$dir/install.sh"
    cp "$project/deploy/egressguard-central.service" "$dir/"
    (cd "$dir" && sha256sum egressguard-linux-amd64 install.sh egressguard-central.service > SHA256SUMS)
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
cmp "$environment" "$scratch/saved-env"

if bash "$installed_manager" update --version v1.2.0; then
    echo 'Failed update unexpectedly succeeded.' >&2
    exit 1
fi
grep -Fxq 'version=v1.1.0' "$metadata"
test "$("$scratch/usr/local/bin/egressguard" --version)" = v1.1.0
grep -Fxq 'original data' "$scratch/var/lib/egressguard/central.sqlite"
test ! -e "$scratch/var/lib/egressguard/central.sqlite-wal"
test -f "$scratch/active"
cmp "$environment" "$scratch/saved-env"

printf 'tampered\n' >> "$scratch/releases/v1.3.0/egressguard-linux-amd64"
cp "$scratch/systemctl.log" "$scratch/before-tamper.log"
if bash "$installed_manager" update --version v1.3.0; then
    echo 'A mismatched checksum was accepted.' >&2
    exit 1
fi
cmp "$scratch/systemctl.log" "$scratch/before-tamper.log"
printf '%s\n' 'Installer fixture passed: install, update, rollback with SQLite recovery, and checksum rejection.'
