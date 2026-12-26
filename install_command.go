package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const installerURL = "https://github.com/xraytools/EgressGuard/releases/latest/download/install.sh"
const maxInstallerSize = 1 << 20

func runInstallBridge(ctx context.Context, args []string) error {
	manager := releaseManager
	if _, err := os.Stat(manager); os.IsNotExist(err) {
		file, err := os.CreateTemp("", "egressguard-install-*.sh")
		if err != nil {
			return err
		}
		manager = file.Name()
		defer os.Remove(manager)
		err = downloadInstaller(ctx, file)
		closeErr := file.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
	} else if err != nil {
		return err
	}
	program, arguments := "bash", append([]string{manager, "install"}, args...)
	if os.Geteuid() != 0 {
		program, arguments = "sudo", append([]string{"--", "bash"}, arguments...)
	}
	command := exec.CommandContext(ctx, program, arguments...)
	command.Stdin, command.Stdout, command.Stderr = os.Stdin, os.Stdout, os.Stderr
	return command.Run()
}

func downloadInstaller(ctx context.Context, destination io.Writer) error {
	client := &http.Client{Timeout: 45 * time.Second, CheckRedirect: func(request *http.Request, prior []*http.Request) error {
		if request.URL.Scheme != "https" || len(prior) >= 5 {
			return fmt.Errorf("invalid installer redirect")
		}
		return nil
	}}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, installerURL, nil)
	if err != nil {
		return err
	}
	response, err := client.Do(request)
	if err != nil {
		return fmt.Errorf("download installer: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("download installer: HTTP %d", response.StatusCode)
	}
	size, err := io.Copy(destination, io.LimitReader(response.Body, maxInstallerSize+1))
	if err != nil {
		return err
	}
	if size == 0 || size > maxInstallerSize {
		return fmt.Errorf("unexpected installer size %d", size)
	}
	return nil
}

var installHostname = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9.-]{0,252}$`)

func (c *central) nodeInstallCommand(request *http.Request, key string) string {
	scheme := "http"
	if c.secureAdminCookie(request) {
		scheme = "https"
	}
	endpoint, err := url.Parse(scheme + "://" + request.Host)
	if err != nil || endpoint.Path != "" || endpoint.User != nil || endpoint.RawQuery != "" || endpoint.Fragment != "" {
		return ""
	}
	if loopback(endpoint.Hostname()) {
		endpoint, err = url.Parse(c.dashboardURL)
		if err != nil || loopback(endpoint.Hostname()) {
			return ""
		}
	}
	return nodeInstallLine(endpoint, key)
}

func nodeInstallLine(endpoint *url.URL, key string) string {
	host := endpoint.Hostname()
	if _, err := netip.ParseAddr(host); err != nil && !installHostname.MatchString(host) {
		return ""
	}
	if strings.Contains(host, "%") || !validKey(key) {
		return ""
	}
	port := endpoint.Port()
	if port == "" {
		port = "80"
		if endpoint.Scheme == "https" {
			port = "443"
		}
	}
	portNumber, err := strconv.ParseUint(port, 10, 16)
	if err != nil || portNumber == 0 {
		return ""
	}
	command := fmt.Sprintf(`sudo bash -c "$(curl -fsSL %s)" @ install --node --ip=%s --port=%d --key=%s`, installerURL, host, portNumber, key)
	if endpoint.Scheme == "https" {
		return command + " --https"
	}
	return command
}
