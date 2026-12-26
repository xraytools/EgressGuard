package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

const defaultDataDir = "/var/lib/egressguard"
const releaseManager = "/usr/local/lib/egressguard/install.sh"
const usage = `Usage: egressguard
       egressguard {install|central|node|login|logout|enable-http|enable-https|update|uninstall|version} [options]`

var version = "dev"

func notifyReady() error {
	address := os.Getenv("NOTIFY_SOCKET")
	if address == "" {
		return nil
	}
	addr := &net.UnixAddr{Name: address, Net: "unixgram"}
	conn, err := net.DialUnix("unixgram", nil, addr)
	if err != nil {
		return fmt.Errorf("notify systemd: %w", err)
	}
	defer conn.Close()
	if _, err = conn.Write([]byte("READY=1")); err != nil {
		return fmt.Errorf("notify systemd: %w", err)
	}
	return nil
}

func main() {
	syscall.Umask(0077)
	if len(os.Args) < 2 {
		if !interactiveTerminal() {
			fmt.Fprintln(os.Stderr, usage)
			os.Exit(2)
		}
		if err := launchTerminalMenu(context.Background()); err != nil {
			log.Fatal(err)
		}
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var err error
	switch os.Args[1] {
	case "central":
		err = startCentral(ctx, os.Args[2:])
	case "node":
		err = startNode(ctx, os.Args[2:])
	case "version", "--version":
		fmt.Println(version)
	case "login", "logout":
		err = runAdminCommand(os.Args[1], os.Args[2:])
	case "enable-http", "enable-https", "renew-https":
		err = runPublicAccess(ctx, os.Args[1], os.Args[2:])
	case "service-unit":
		err = printServiceUnit(os.Stdout, os.Args[2:])
	case "install":
		err = runInstallBridge(ctx, os.Args[2:])
	case "update", "uninstall":
		manager := exec.Command(releaseManager, os.Args[1:]...)
		manager.Stdin, manager.Stdout, manager.Stderr = os.Stdin, os.Stdout, os.Stderr
		if err = manager.Run(); errors.Is(err, os.ErrNotExist) {
			err = fmt.Errorf("release manager missing; managed maintenance commands require installation with install.sh")
		}
	case "help", "-h", "--help":
		fmt.Println(usage)
	default:
		err = fmt.Errorf("unknown mode %q", os.Args[1])
	}
	if err != nil && !errors.Is(err, flag.ErrHelp) {
		log.Fatal(err)
	}
}

func loopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func ensureDir(dir string) (string, error) {
	path, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	if err = os.MkdirAll(path, 0700); err != nil {
		return "", err
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if info.Mode().Perm()&0077 != 0 {
		return "", fmt.Errorf("state directory %s must be private (mode 0700)", path)
	}
	return path, nil
}

func startCentral(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("central", flag.ContinueOnError)
	listen := flags.String("listen", "127.0.0.1:8787", "HTTP listen address")
	dir := flags.String("data-dir", defaultDataDir, "private state directory")
	cert := flags.String("tls-cert", "", "TLS certificate chain path")
	key := flags.String("tls-key", "", "TLS private key path")
	nft := flags.String("nft", "nft", "path to nft")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments")
	}
	host, _, err := net.SplitHostPort(*listen)
	if err != nil {
		return err
	}
	if (*cert == "") != (*key == "") {
		return errors.New("supply both TLS files or leave both empty for HTTP")
	}
	binary, err := exec.LookPath(*nft)
	if err != nil {
		return fmt.Errorf("nft is required: %w", err)
	}
	state, err := ensureDir(*dir)
	if err != nil {
		return err
	}
	database, err := openStore(filepath.Join(state, "central.sqlite"))
	if err != nil {
		return err
	}
	defer database.db.Close()
	nonce, err := token(32)
	if err != nil {
		return err
	}
	c := &central{store: database, dir: state, csrf: nonce, publicHTTP: *cert == "" && !loopback(host), firewall: &firewall{binary: binary}, notifyApply: make(chan struct{}, 1), notifyDNS: make(chan struct{}, 1)}
	srv := &http.Server{Addr: *listen, Handler: c.handler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 45 * time.Second, MaxHeaderBytes: 16384}
	if *cert != "" {
		certificate, err := tls.LoadX509KeyPair(*cert, *key)
		if err != nil {
			return err
		}
		srv.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{certificate}}
	}
	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	defer listener.Close()
	listenAddress := listener.Addr().(*net.TCPAddr).AddrPort()
	if listenAddress.Addr().IsUnspecified() && srv.TLSConfig != nil {
		// A wildcard listener may sit behind NAT, where the certificate carries the public IP.
		if ip, ok := certificatePublicIP(srv.TLSConfig.Certificates[0].Leaf); ok {
			listenAddress = netip.AddrPortFrom(ip, listenAddress.Port())
		}
	}
	dashboardURL := detectDashboardURL(listenAddress, srv.TLSConfig != nil)
	c.dashboardURL = dashboardURL
	stopAdmin, err := startAdminSocket(state, dashboardURL, &c.access)
	if err != nil {
		return fmt.Errorf("start dashboard control: %w", err)
	}
	defer stopAdmin()
	if err := c.applyLocalPolicy(ctx); err != nil {
		return fmt.Errorf("initial central firewall apply: %w", err)
	}
	serviceCtx, cancel := context.WithCancel(ctx)
	var workers sync.WaitGroup
	workers.Add(2)
	go func() { defer workers.Done(); c.runPolicy(serviceCtx) }()
	go func() { defer workers.Done(); c.runDNS(serviceCtx) }()
	defer func() { cancel(); workers.Wait() }()

	go func() {
		<-serviceCtx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdown); err != nil {
			log.Printf("HTTP shutdown: %v", err)
		}
	}()
	if err := notifyReady(); err != nil {
		return err
	}
	log.Printf("central listening on %s", listener.Addr())
	if *cert != "" {
		err = srv.ServeTLS(listener, "", "")
	} else {
		err = srv.Serve(listener)
	}
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func startNode(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("node", flag.ContinueOnError)
	centralURL := flags.String("central", os.Getenv("EGRESSGUARD_CENTRAL_URL"), "central server URL")
	dir := flags.String("data-dir", defaultDataDir, "private state directory")
	interval := flags.Duration("poll", 30*time.Second, "snapshot polling interval")
	nft := flags.String("nft", "nft", "path to nft")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments")
	}
	if *interval < 5*time.Second {
		return fmt.Errorf("poll interval must be at least 5 seconds")
	}
	key := os.Getenv("EGRESSGUARD_NODE_KEY")
	if !validKey(key) {
		return fmt.Errorf("set EGRESSGUARD_NODE_KEY to the key generated by central")
	}
	endpoint, err := url.Parse(*centralURL)
	if err != nil || endpoint.Host == "" || endpoint.Hostname() == "" || endpoint.User != nil || endpoint.RawQuery != "" || endpoint.Fragment != "" ||
		(endpoint.Path != "" && endpoint.Path != "/") || (endpoint.Scheme != "https" && endpoint.Scheme != "http") {
		return fmt.Errorf("set a central HTTP or HTTPS URL")
	}
	binary, err := exec.LookPath(*nft)
	if err != nil {
		return fmt.Errorf("nft is required: %w", err)
	}
	state, err := ensureDir(*dir)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	a := &agent{dir: state, key: key, central: endpoint, client: client, firewall: &firewall{binary: binary}}
	return a.run(ctx, *interval)
}
