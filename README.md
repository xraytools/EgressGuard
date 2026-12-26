# EgressGuard

EgressGuard is a centralized outbound traffic blocking tool for Linux. It resolves blocked domains to IPv4 and IPv6 addresses, synchronizes the blocklist to authenticated nodes, and applies it with nftables.

## Install

Run this command on your Linux server. The installer prompts you to choose central or node mode.

```bash
egressguard_installer=$(curl -fsSL https://github.com/xraytools/EgressGuard/releases/latest/download/install.sh) && test -n "$egressguard_installer" && sudo bash -c "$egressguard_installer" -- install --repo xraytools/EgressGuard
```

## Run

Open the interactive menu on your server.

```bash
egressguard
```
