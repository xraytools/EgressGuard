# Contributing

We’d be happy to have you contribute to EgressGuard.

## Setup Workflow

**Development.** Use Go 1.24 or newer. The installer tests simulate Linux services without changing host settings.

| Command | Description |
| --- | --- |
| `go mod download` | Download dependencies. |
| `go fmt ./...` | Format Go code. |
| `go build ./...` | Build the project. |
| `go test -race ./...` | Run tests with race detection. |
| `EGRESSGUARD_BROWSER_TEST=1 go test -count=1 -run TestBrowserDashboard .` | Run dashboard tests in local Chrome. |
| `go vet ./...` | Run static analysis. |
| `npm ci --prefix tooling/ui` | Install the local Tailwind build tool. |
| `npm run --prefix tooling/ui build` | Regenerate the stylesheet after editing web templates or styles. |
| `bash -n install.sh` | Check installer syntax. |
| `bash tests/installer.sh` | Test installation, update and rollback. |

Use Node.js 20 or newer to rebuild the stylesheet. The Go build embeds the generated stylesheet, templates and theme script. Commit the regenerated stylesheet with UI changes. Production hosts do not need Node.js. Browser tests use Node.js 22 or newer and Chrome. Set `BROWSER_BIN` if Chrome is outside your PATH. Pull requests build and compare the checked-in CSS before running the browser tests.

**Server setup.** Use one mode per Linux host with systemd, nftables, curl and flock. Download `install.sh` from the [release page](https://github.com/xraytools/EgressGuard/releases/latest).

| Command | Description |
| --- | --- |
| `sudo bash install.sh install` | Install the central server. |
| `sudo egressguard install --node` | Install a node and prompt for missing connection settings. |
| `sudo egressguard enable-http` | Make an existing loopback dashboard reachable on the server IP without TLS. |
| `sudo egressguard enable-https` | Obtain a public IP certificate, enable HTTPS and schedule renewal on central. |
| `egressguard` | Open the interactive menu for dashboard, service, firewall and maintenance commands. |
| `sudo egressguard login` | Print the automatically generated IP-based URL and a one-time code. |
| `sudo egressguard logout` | Revoke the active session and pending code. |
| `sudo egressguard update` | Install the latest stable release. |
| `sudo bash install.sh update` | Transition an older managed install using the latest downloaded installer. |
| `sudo egressguard uninstall` | Remove the managed service and archive its configuration and data. |
| `sudo nft list table inet egressguard` | Inspect the active blocklist rules. |

- **Direct access.** Fresh central installs serve the dashboard over HTTP on port 8787. To switch an existing loopback installation, run `sudo egressguard enable-http`. Pass `--local` for loopback-only setup. TCP 8787 must be reachable from your browser. HTTP leaves dashboard traffic unencrypted, so restrict access to a trusted network or your IP.
- **Optional HTTPS.** Use `--public` on a fresh install or `sudo egressguard enable-https` on an existing central server. Certificate validation needs public TCP 80. Use `--webroot /absolute/path` if a web server already owns that port, or `--ip` if behind NAT. Remote nodes can use HTTP or HTTPS.
- **Terminal menu.** Enter a number to choose an option. Use `0` to go back or exit from the main menu. Direct commands remain available for scripts. Set `NO_COLOR=1` for a color-free menu.
- **Dashboard.** Run the login command on the central server, open the printed URL and enter the code. No dashboard URL setting is required. Local mode listens on `127.0.0.1:8787` by default. Codes expire after five minutes, five failed attempts or one use. One session is allowed for up to eight hours, with a 30-minute idle timeout. The Nodes table shows the central server’s local firewall status and last successful apply time.
- **Nodes.** Create a node in the dashboard and run its install command on the remote server. To enter parameters manually, use `sudo egressguard install --node --ip=SERVER --port=8787 --key=KEY`. Add `--https` for TLS. HTTP sends node keys unencrypted. Keep HTTP on a trusted network and prefer the key prompt if shell history is shared.
- **Maintenance.** Back up central SQLite data with SQLite’s backup facility. Managed updates preserve settings and roll back if startup fails. For the first update from a release with separate service files, download the latest installer from the release page and run it with `update`. Later updates use `sudo egressguard update`. Pass `--version` with a release tag to select a specific version. Keep another way to reach the host before changing the blocklist. Uninstall prints the backup paths and keeps existing update backups. Add `--yes` for unattended removal.
- **Manual setup.** Use the matching systemd unit and environment example in `deploy`. Set `/etc/egressguard` to mode `0700` and environment files to `0600`.

## Schema Workflow

- Central manages policy in SQLite, resolves domains and serves the dashboard and authenticated node API. Failed DNS lookups keep the last successful addresses.
- SQLite stores each address or CIDR once and keeps its domain relationships separately. Unblock exceptions can cover an address or a range. Upgrade nodes before sending CIDR policies.
- Nodes fetch policy snapshots, report their status and retain the last valid snapshot during outages. Both modes apply IPv4 and IPv6 blocks through a dedicated nftables table. Unblock exceptions also suppress addresses found through DNS.
- The deployment files define systemd services and are embedded in the binary. The tagged release workflow publishes the installer and Linux builds for amd64 and arm64.

## Contribution Workflow

Use feature branches, follow Conventional Commits and open a pull request for review.
