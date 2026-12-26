package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"embed"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	centralService        = "egressguard-central.service"
	httpsRenewService     = "egressguard-https-renew.service"
	httpsRenewTimer       = "egressguard-https-renew.timer"
	acmeCertificateName   = "egressguard-public-ip"
	publicDashboardPort   = "8787"
	minimumCertbotMajor   = 5
	minimumCertbotMinor   = 4
	managedCertbotVersion = "5.12.1"
)

//go:embed deploy/egressguard-https-renew.service deploy/egressguard-https-renew.timer
var httpsUnits embed.FS

var certbotVersionPattern = regexp.MustCompile(`\bcertbot\s+([0-9]+)\.([0-9]+)`)

type publicHTTPS struct {
	configDir string
	unitDir   string
	binDir    string
}

func runPublicHTTPS(ctx context.Context, action string, args []string) error {
	flags := flag.NewFlagSet(action, flag.ContinueOnError)
	var suppliedIP, webroot *string
	if action == "enable-https" {
		suppliedIP = flags.String("ip", "", "public IP if it is not assigned to a local interface")
		webroot = flags.String("webroot", "", "existing HTTP webroot for the public IP")
	}
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	if runtime.GOOS != "linux" || os.Geteuid() != 0 {
		return errors.New("run this command with sudo on the central Linux server")
	}
	lock, err := os.OpenFile("/run/lock/egressguard-release.lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return errors.New("another EgressGuard install, update or HTTPS operation is running")
	}

	manager := publicHTTPS{configDir: "/etc/egressguard", unitDir: "/etc/systemd/system", binDir: "/usr/local/lib/egressguard"}
	if action == "renew-https" {
		return manager.renew(ctx)
	}
	addresses, err := net.InterfaceAddrs()
	if err != nil && *suppliedIP == "" {
		return fmt.Errorf("list server addresses: %w", err)
	}
	ip, bindHost, err := publicListenerAddress(*suppliedIP, addresses)
	if err != nil {
		return err
	}
	if *webroot != "" {
		info, err := os.Stat(*webroot)
		if !filepath.IsAbs(*webroot) || err != nil || !info.IsDir() {
			return errors.New("--webroot must be an existing absolute directory served on HTTP port 80")
		}
	}
	return manager.enable(ctx, ip, bindHost, *webroot)
}

func publicListenerAddress(supplied string, addresses []net.Addr) (ip netip.Addr, bindHost string, err error) {
	if supplied != "" {
		ip, err = netip.ParseAddr(supplied)
		if err != nil || !publicAddress(ip.Unmap()) {
			return netip.Addr{}, "", errors.New("--ip must be a public IPv4 or IPv6 address")
		}
		ip = ip.Unmap()
	}

	var first netip.Addr
	for _, address := range addresses {
		prefix, parseErr := netip.ParsePrefix(address.String())
		if parseErr != nil {
			continue
		}
		candidate := prefix.Addr().Unmap()
		if ip.IsValid() && candidate == ip {
			return ip, ip.String(), nil
		}
		if publicAddress(candidate) && (!first.IsValid() || (candidate.Is4() && !first.Is4())) {
			first = candidate
		}
	}
	if ip.IsValid() {
		if ip.Is4() {
			return ip, "0.0.0.0", nil
		}
		return ip, "::", nil
	}
	if first.IsValid() {
		return first, first.String(), nil
	}
	return netip.Addr{}, "", errors.New("no public IP is assigned to a local interface; for NAT use --ip with the forwarded public IP")
}

var nonPublicNetworks = []netip.Prefix{
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("2001:db8::/32"),
}

func publicAddress(ip netip.Addr) bool {
	if ip.Zone() != "" || !ip.IsGlobalUnicast() || ip.IsPrivate() || sharedIPv4Range.Contains(ip) {
		return false
	}
	for _, reserved := range nonPublicNetworks {
		if reserved.Contains(ip) {
			return false
		}
	}
	return true
}

func (p publicHTTPS) enable(ctx context.Context, ip netip.Addr, bindHost, webroot string) error {
	envFile := filepath.Join(p.configDir, "central.env")
	original, err := os.ReadFile(envFile)
	if err != nil {
		return fmt.Errorf("read central settings: %w", err)
	}
	if err := execute(ctx, "systemctl", "is-active", "--quiet", centralService); err != nil {
		return fmt.Errorf("the installed central service must be active: %w", err)
	}
	certDirectory := filepath.Join(p.acmeDir(), "live", acmeCertificateName)
	certPath, keyPath := filepath.Join(certDirectory, "fullchain.pem"), filepath.Join(certDirectory, "privkey.pem")
	if existing := centralSetting(original, "EGRESSGUARD_TLS_CERT"); existing != "" {
		if existing != certPath || centralSetting(original, "EGRESSGUARD_TLS_KEY") != keyPath {
			return errors.New("central already has custom TLS settings; the existing certificate was left in place")
		}
		certificate, err := readCertificateLeaf(certPath)
		if err != nil {
			return err
		}
		if previousIP, ok := certificatePublicIP(certificate); !ok || previousIP != ip {
			return errors.New("central already uses a managed certificate for a different IP")
		}
	}

	certbot, err := p.findCertbot(ctx, true)
	if err != nil {
		return err
	}
	args := []string{"certonly", "--non-interactive", "--agree-tos", "--register-unsafely-without-email", "--keep-until-expiring",
		"--preferred-profile", "shortlived", "--cert-name", acmeCertificateName, "--ip-address", ip.String()}
	if webroot == "" {
		args = append(args, "--standalone")
	} else {
		args = append(args, "--webroot", "--webroot-path", webroot)
	}
	if err := executeVisible(ctx, certbot, append(args, p.certbotDirectories()...)...); err != nil {
		return fmt.Errorf("issue the IP certificate: %w (the public IP must accept HTTP on port 80)", err)
	}
	if err := verifyIPCertificate(certPath, keyPath, ip); err != nil {
		return err
	}

	updated := updateCentralTLS(original, net.JoinHostPort(bindHost, publicDashboardPort), certPath, keyPath)
	if err := writeConfigAtomically(envFile, updated, 0600); err != nil {
		return err
	}
	activationErr := execute(ctx, "systemctl", "restart", centralService)
	if activationErr == nil {
		activationErr = checkServedCertificate(bindHost, ip, certPath)
	}
	if activationErr == nil {
		activationErr = p.configureRenewal(ctx)
	}
	if err := activationErr; err != nil {
		recoveryCtx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		if restoreErr := writeConfigAtomically(envFile, original, 0600); restoreErr != nil {
			return errors.Join(err, fmt.Errorf("restore central settings: %w", restoreErr))
		}
		if restartErr := execute(recoveryCtx, "systemctl", "restart", centralService); restartErr != nil {
			return errors.Join(err, fmt.Errorf("restart with prior settings: %w", restartErr))
		}
		return fmt.Errorf("previous dashboard settings restored: %w", err)
	}

	fmt.Printf("Dashboard: https://%s/\nRun sudo egressguard login for a one-time code.\nThe dashboard port must be reachable from your browser.\n", net.JoinHostPort(ip.String(), publicDashboardPort))
	return nil
}

func checkServedCertificate(bindHost string, ip netip.Addr, certPath string) error {
	if bindHost == "0.0.0.0" {
		bindHost = "127.0.0.1"
	} else if bindHost == "::" {
		bindHost = "::1"
	}
	expected, err := readCertificateLeaf(certPath)
	if err != nil {
		return err
	}
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	connection, err := tls.DialWithDialer(dialer, "tcp", net.JoinHostPort(bindHost, publicDashboardPort), &tls.Config{
		ServerName: ip.String(),
		MinVersion: tls.VersionTLS12,
	})
	if err != nil {
		return fmt.Errorf("check the local HTTPS listener: %w", err)
	}
	defer connection.Close()
	if !connection.ConnectionState().PeerCertificates[0].Equal(expected) {
		return errors.New("dashboard is still serving an older certificate")
	}
	return nil
}

func readCertificateLeaf(path string) (*x509.Certificate, error) {
	file, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(file)
	if block == nil || block.Type != "CERTIFICATE" {
		return nil, errors.New("invalid certificate PEM")
	}
	return x509.ParseCertificate(block.Bytes)
}

func (p publicHTTPS) acmeDir() string {
	return filepath.Join(p.configDir, "acme")
}

func (p publicHTTPS) certbotDirectories() []string {
	base := p.acmeDir()
	return []string{"--config-dir", base, "--work-dir", filepath.Join(base, "work"), "--logs-dir", filepath.Join(base, "logs")}
}

func (p publicHTTPS) configureRenewal(ctx context.Context) error {
	for _, name := range []string{httpsRenewService, httpsRenewTimer} {
		content, err := httpsUnits.ReadFile("deploy/" + name)
		if err != nil {
			return err
		}
		if err := writeConfigAtomically(filepath.Join(p.unitDir, name), content, 0644); err != nil {
			return err
		}
	}
	if err := execute(ctx, "systemctl", "daemon-reload"); err != nil {
		return err
	}
	return execute(ctx, "systemctl", "enable", "--now", httpsRenewTimer)
}

func (p publicHTTPS) renew(ctx context.Context) error {
	env, err := os.ReadFile(filepath.Join(p.configDir, "central.env"))
	if err != nil {
		return err
	}
	certDir := filepath.Join(p.acmeDir(), "live", acmeCertificateName)
	certPath, keyPath := filepath.Join(certDir, "fullchain.pem"), filepath.Join(certDir, "privkey.pem")
	if centralSetting(env, "EGRESSGUARD_TLS_CERT") != certPath || centralSetting(env, "EGRESSGUARD_TLS_KEY") != keyPath {
		return nil
	}
	host, port, err := net.SplitHostPort(centralSetting(env, "EGRESSGUARD_LISTEN"))
	if err != nil || port != publicDashboardPort {
		return errors.New("invalid managed dashboard listener")
	}
	certificate, err := readCertificateLeaf(certPath)
	if err != nil {
		return err
	}
	ip, ok := certificatePublicIP(certificate)
	if !ok {
		return errors.New("managed certificate must contain one public IP")
	}
	certbot, err := p.findCertbot(ctx, false)
	if err != nil {
		return err
	}
	args := append([]string{"renew", "--non-interactive", "--cert-name", acmeCertificateName}, p.certbotDirectories()...)
	if err := executeVisible(ctx, certbot, args...); err != nil {
		return err
	}
	if err := verifyIPCertificate(certPath, keyPath, ip); err != nil {
		return err
	}
	if err := execute(ctx, "systemctl", "is-active", "--quiet", centralService); err != nil {
		return nil
	}
	if checkServedCertificate(host, ip, certPath) == nil {
		return nil
	}
	if err := execute(ctx, "systemctl", "try-restart", centralService); err != nil {
		return err
	}
	return checkServedCertificate(host, ip, certPath)
}

func centralSetting(file []byte, key string) string {
	for _, line := range strings.Split(string(file), "\n") {
		name, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if ok && strings.TrimSpace(name) == key {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func certificatePublicIP(certificate *x509.Certificate) (netip.Addr, bool) {
	if certificate == nil || len(certificate.IPAddresses) != 1 {
		return netip.Addr{}, false
	}
	ip, ok := netip.AddrFromSlice(certificate.IPAddresses[0])
	ip = ip.Unmap()
	return ip, ok && publicAddress(ip)
}

func (p publicHTTPS) findCertbot(ctx context.Context, install bool) (string, error) {
	venv := filepath.Join(p.binDir, "certbot")
	managed := filepath.Join(venv, "bin", "certbot")
	if certbotSupportsIP(ctx, managed) {
		return managed, nil
	}
	if system, err := exec.LookPath("certbot"); err == nil && certbotSupportsIP(ctx, system) {
		return system, nil
	}
	if !install {
		return "", errors.New("no IP-capable Certbot was found; run sudo egressguard enable-https to repair the certificate manager")
	}

	if err := createCertbotEnvironment(ctx, venv); err != nil {
		return "", err
	}
	if err := executeVisible(ctx, filepath.Join(venv, "bin", "python"),
		"-m", "pip", "--isolated", "--disable-pip-version-check", "install", "--index-url", "https://pypi.org/simple",
		"certbot=="+managedCertbotVersion); err != nil {
		return "", fmt.Errorf("install Certbot in its private environment: %w", err)
	}
	if !certbotSupportsIP(ctx, managed) {
		return "", errors.New("installed Certbot could not be verified")
	}
	return managed, nil
}

func createCertbotEnvironment(ctx context.Context, venv string) error {
	if python, err := exec.LookPath("python3"); err == nil {
		if err := execute(ctx, python, "-c", "import sys; sys.exit(sys.version_info < (3, 11))"); err != nil {
			return errors.New("automatic Certbot setup requires Python 3.11+; an existing Certbot 5.4+ also works")
		}
	}
	if err := createPythonVenv(ctx, venv); err == nil {
		return nil
	} else if _, packageErr := exec.LookPath("apt-get"); packageErr != nil {
		return fmt.Errorf("create the isolated Certbot environment; install Python 3.11+ with venv or Certbot 5.4+: %w", err)
	}
	if err := executeVisible(ctx, "apt-get", "update"); err != nil {
		return fmt.Errorf("refresh package lists for python3-venv: %w", err)
	}
	if err := executeVisible(ctx, "apt-get", "install", "-y", "--no-install-recommends", "python3-venv"); err != nil {
		return fmt.Errorf("install python3-venv: %w", err)
	}
	return createPythonVenv(ctx, venv)
}

func createPythonVenv(ctx context.Context, venv string) error {
	python, err := exec.LookPath("python3")
	if err != nil {
		return err
	}
	if err := execute(ctx, python, "-c", "import sys; sys.exit(sys.version_info < (3, 11))"); err != nil {
		return errors.New("automatic Certbot setup requires Python 3.11+; an existing Certbot 5.4+ also works")
	}
	return execute(ctx, python, "-m", "venv", venv)
}

func certbotSupportsIP(ctx context.Context, binary string) bool {
	output, err := exec.CommandContext(ctx, binary, "--version").CombinedOutput()
	if err != nil {
		return false
	}
	parts := certbotVersionPattern.FindSubmatch(output)
	if len(parts) != 3 {
		return false
	}
	major, majorErr := strconv.Atoi(string(parts[1]))
	minor, minorErr := strconv.Atoi(string(parts[2]))
	return majorErr == nil && minorErr == nil &&
		(major > minimumCertbotMajor || major == minimumCertbotMajor && minor >= minimumCertbotMinor)
}

func verifyIPCertificate(certPath, keyPath string, ip netip.Addr) error {
	pair, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		return fmt.Errorf("load the issued certificate: %w", err)
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return err
	}
	options := x509.VerifyOptions{DNSName: ip.String(), Intermediates: x509.NewCertPool()}
	for _, raw := range pair.Certificate[1:] {
		intermediate, err := x509.ParseCertificate(raw)
		if err != nil {
			return err
		}
		options.Intermediates.AddCert(intermediate)
	}
	if _, err := leaf.Verify(options); err != nil {
		return fmt.Errorf("verify the trusted certificate for %s: %w", ip, err)
	}
	return nil
}

func updateCentralTLS(original []byte, listen, certPath, keyPath string) []byte {
	var output strings.Builder
	for _, line := range strings.Split(strings.TrimRight(string(original), "\n"), "\n") {
		name, _, assignment := strings.Cut(strings.TrimSpace(line), "=")
		switch strings.TrimSpace(name) {
		case "EGRESSGUARD_LISTEN", "EGRESSGUARD_TLS_CERT", "EGRESSGUARD_TLS_KEY":
			if assignment {
				continue
			}
		}
		if line != "" {
			output.WriteString(line + "\n")
		}
	}
	fmt.Fprintf(&output, "EGRESSGUARD_LISTEN=%s\nEGRESSGUARD_TLS_CERT=%s\nEGRESSGUARD_TLS_KEY=%s\n", listen, certPath, keyPath)
	return []byte(output.String())
}

func writeConfigAtomically(path string, contents []byte, mode os.FileMode) error {
	temp, err := os.CreateTemp(filepath.Dir(path), ".egressguard-config-*")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	if err := temp.Chmod(mode); err != nil {
		temp.Close()
		return err
	}
	_, writeErr := temp.Write(contents)
	if err := errors.Join(writeErr, temp.Close()); err != nil {
		return err
	}
	return os.Rename(temp.Name(), path)
}

func execute(ctx context.Context, command string, args ...string) error {
	output, err := exec.CommandContext(ctx, command, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %s: %w %s", command, strings.Join(args, " "), err, strings.TrimSpace(string(output)))
	}
	return nil
}

func executeVisible(ctx context.Context, command string, args ...string) error {
	process := exec.CommandContext(ctx, command, args...)
	process.Stdout = os.Stdout
	process.Stderr = os.Stderr
	return process.Run()
}
