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
| `sudo bash install.sh install --repo xraytools/EgressGuard` | Install central or node mode. |
| `sudo egressguard enable-https` | Obtain a public IP certificate, enable HTTPS and schedule renewal on central. |
| `sudo egressguard login` | Print the automatically generated IP-based URL and a one-time code. |
| `sudo egressguard logout` | Revoke the active session and pending code. |
| `sudo egressguard update` | Install the latest stable release. |
| `sudo egressguard uninstall` | Remove the managed service and archive its configuration and data. |
| `sudo nft list table inet egressguard` | Inspect the active blocklist rules. |

- **Direct access.** Fresh central installs attempt public HTTPS automatically. Pass `--local` for loopback-only setup. If HTTPS setup fails, the local central installation stays intact. On an existing central server, run `sudo egressguard enable-https`. The command detects the public IP and uses Certbot 5.4+ or installs an isolated copy with Python 3.11+. On Debian-based systems it can install `python3-venv` if needed. TCP 80 must accept ACME validation, and TCP 8787 must be reachable from your browser. If a web server already owns port 80, use `--webroot /absolute/path` for the HTTP site serving that IP. Use `--ip` if the server is behind NAT. The installer leaves existing firewall and provider rules alone.
- **Dashboard.** Run the login command on the central server, open the printed URL and enter the code. No dashboard URL setting is required. Local mode listens on `127.0.0.1:8787` by default. Listening on a non-loopback address requires TLS. Codes expire after five minutes, five failed attempts or one use. One session is allowed for up to eight hours, with a 30-minute idle timeout. The Nodes table shows the central server’s local firewall status and last successful apply time.
- **Nodes.** Create a separate key for each node in the dashboard and enter it with the central HTTPS URL. After rotating a key, update the node environment and restart the agent.
- **Maintenance.** Back up central SQLite data with SQLite’s backup facility. Managed updates preserve settings and roll back if startup fails. Pass `--version` with a release tag to select a specific version. Keep another way to reach the host before changing the blocklist. Uninstall prints the backup paths and keeps existing update backups. Add `--yes` for unattended removal.
- **Manual setup.** Use the matching systemd unit and environment example in `deploy`. Set `/etc/egressguard` to mode `0700` and environment files to `0600`.

## Schema Workflow

- Central manages policy in SQLite, resolves domains and serves the dashboard and authenticated node API. Failed DNS lookups keep the last successful addresses.
- Nodes fetch policy snapshots, report their status and retain the last valid snapshot during outages. Both modes apply IPv4 and IPv6 blocks through a dedicated nftables table. Unblock exceptions also suppress addresses found through DNS.
- The deployment files define systemd services. The tagged release workflow publishes the installer and Linux builds for amd64 and arm64.

## Contribution Workflow

Use feature branches, follow Conventional Commits and open a pull request for review.
