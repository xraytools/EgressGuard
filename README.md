# EgressGuard

EgressGuard is a centralized outbound traffic blocking tool for Linux. It resolves blocked domains to IPv4 and IPv6 addresses, synchronizes the blocklist to authenticated nodes, and applies it with nftables.

## Install

Install the central server.

```bash
sudo bash -c "$(curl -fsSL https://github.com/xraytools/EgressGuard/releases/latest/download/install.sh)" @ install
```

For a node, copy its install command from the central dashboard.

## Run

Open the interactive menu on your server.

```bash
egressguard
```

## License

EgressGuard is licensed under the [GNU General Public License v3.0 only](LICENSE).
