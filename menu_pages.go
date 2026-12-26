package main

func egressGuardMenu() *menuPage {
	sessions := &menuPage{
		title:       "Dashboard / Sign-in",
		description: "Temporary access to the central dashboard.\nThis section is for the central server.",
		entries: []menuEntry{
			{
				title: "Get sign-in link and code", description: "Generate a one-time dashboard code.",
				action: menuAction{
					args: []string{"login"}, privileged: true,
					details: "Open the printed link in a browser and enter the code.\nThe code expires after five minutes or one use.",
				},
			},
			{
				title: "End dashboard session", description: "Revoke the active session and any pending code.",
				action: menuAction{
					args: []string{"logout"}, privileged: true,
					details: "Anyone signed in to the dashboard will need a new code.",
					confirm: "Revoke dashboard access now?",
				},
			},
		},
	}
	networkAccess := &menuPage{
		title:       "Dashboard / Network access",
		description: "Choose how to reach the central dashboard on port 8787.",
		entries: []menuEntry{
			{
				title: "Enable direct HTTP", description: "Open the dashboard at http://SERVER-IP:8787.",
				action: menuAction{
					args: []string{"enable-http"}, privileged: true,
					details: "No certificate or port 80 is needed. HTTP is unencrypted.\nLimit access to a trusted network or your IP. HTTPS also protects node keys in transit.",
					confirm: "Enable direct HTTP?",
				},
			},
			{
				title: "Enable HTTPS", description: "Set up a public IP certificate and automatic renewal.",
				action: menuAction{
					args: []string{"enable-https"}, privileged: true,
					details: "Use this to encrypt dashboard traffic and node sync.\nCertificate validation requires inbound TCP 80.\nFor an existing web server, use enable-https --webroot PATH.",
					confirm: "Configure HTTPS now?",
				},
			},
		},
	}
	dashboard := &menuPage{
		title: "Web dashboard", description: "Manage dashboard access and how the central server listens.",
		entries: []menuEntry{
			{title: "Sign-in and sessions", description: "Get a login code or revoke access.", page: sessions},
			{title: "Network access", description: "Set up direct HTTP or optional HTTPS.", page: networkAccess},
		},
	}

	services := &menuPage{
		title: "Services", description: "Check startup, read recent logs or restart the installed service.",
		entries: []menuEntry{
			{title: "Central service", description: "Dashboard, DNS and policy distribution.", page: serviceMenu("Central service", centralService)},
			{title: "Node agent", description: "Policy sync and firewall application.", page: serviceMenu("Node agent", "egressguard-node.service")},
		},
	}

	firewall := &menuPage{
		title: "Firewall", description: "Inspect rules and destinations currently enforced on this host.",
		entries: []menuEntry{
			{
				title: "Show policy table", description: "View EgressGuard rules, sets and match counters.",
				action: menuAction{
					program: "nft", args: []string{"list", "table", "inet", tableName}, privileged: true,
					details: "Lists the dedicated EgressGuard table without changing it.",
				},
			},
			{
				title: "Show blocked addresses", description: "Inspect the IPv4 or IPv6 destination set.",
				page: &menuPage{
					title: "Firewall / Blocked addresses", description: "View the addresses in the kernel, including current DNS results.",
					entries: []menuEntry{
						{
							title: "IPv4 blocklist", description: "Print the active IPv4 set.",
							action: menuAction{
								program: "nft", args: []string{"list", "set", "inet", tableName, "blocked_v4"}, privileged: true,
								details: "Shows the IPv4 destinations blocked by this host.",
							},
						},
						{
							title: "IPv6 blocklist", description: "Print the active IPv6 set.",
							action: menuAction{
								program: "nft", args: []string{"list", "set", "inet", tableName, "blocked_v6"}, privileged: true,
								details: "Shows the IPv6 destinations blocked by this host.",
							},
						},
					},
				},
			},
		},
	}

	install := &menuPage{
		title: "Maintenance / Install", description: "Install this portable binary as a managed systemd service.",
		entries: []menuEntry{
			{
				title: "Install central", description: "Install the dashboard and blocklist manager on this host.",
				action: menuAction{
					args: []string{"install"}, privileged: true,
					details: "Central is the default installation. The dashboard starts on port 8787.",
					confirm: "Install central on this host?",
				},
			},
			{
				title: "Install or pair node", description: "Apply a remote central server’s blocklist on this host.",
				action: menuAction{
					args: []string{"install", "--node"}, privileged: true,
					details: "Enter the central host, port and node key. Use the dashboard’s copyable command for HTTPS or unattended setup.",
					confirm: "Configure this host as a node?",
				},
			},
		},
	}

	maintenance := &menuPage{
		title: "Maintenance", description: "Manage the installed release and deployment.",
		entries: []menuEntry{
			{
				title: "Show version", description: "Check the version of the running command.",
				action: menuAction{args: []string{"version"}, details: "Prints the version of this EgressGuard binary."},
			},
			{
				title: "Update EgressGuard", description: "Install the latest stable release.",
				action: menuAction{
					args: []string{"update"}, privileged: true,
					details: "The updater preserves settings and backs up local state.\nThe managed service may restart.",
					confirm: "Update now?",
				},
			},
			{
				title: "Uninstall EgressGuard", description: "Remove the managed installation and archive local data.",
				action: menuAction{
					args: []string{"uninstall", "--yes"}, privileged: true, exitOnDone: true,
					details: "Stops the service and removes its firewall table.\nConfiguration and data are archived. Backup paths are printed.",
					confirm: "Uninstall and archive data now?",
				},
			},
			{title: "Install EgressGuard", description: "Install central or pair a node.", page: install},
		},
	}

	return &menuPage{
		title: "Main menu", description: "Manage the dashboard, services and blocklist on this host.",
		entries: []menuEntry{
			{title: "Web dashboard", description: "Login codes, sessions and HTTP or HTTPS access.", page: dashboard},
			{title: "Services", description: "Status, logs and restart options for central and node.", page: services},
			{title: "Firewall", description: "Read live rules and blocked IP sets.", page: firewall},
			{title: "Maintenance", description: "Install, version, update and uninstall.", page: maintenance},
		},
	}
}

func serviceMenu(title, unit string) *menuPage {
	return &menuPage{
		title: title, description: "Inspect or manage the " + unit + " systemd unit.",
		entries: []menuEntry{
			{
				title: "Service status", description: "Show whether the unit is loaded, active and healthy.",
				action: menuAction{
					program: "systemctl", args: []string{"show", "--no-pager", "--property=LoadState,ActiveState,SubState,Result,MainPID", unit},
					details: "Check service activity, last result and main process ID.",
				},
			},
			{
				title: "Recent logs", description: "Read the last 40 journal entries.",
				action: menuAction{
					program: "journalctl", args: []string{"--unit", unit, "--lines=40", "--no-pager"}, privileged: true,
					details: "Recent service events can help explain startup or policy errors.",
				},
			},
			{
				title: "Restart service", description: "Restart the unit after confirmation.",
				action: menuAction{
					program: "systemctl", args: []string{"restart", unit}, privileged: true,
					details: "The service may be briefly unavailable during restart.",
					confirm: "Restart now?",
				},
			},
		},
	}
}
