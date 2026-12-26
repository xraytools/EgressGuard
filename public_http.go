package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"time"
)

const publicHTTPListener = "[::]:" + publicDashboardPort

func (p dashboardAccess) enableHTTP(ctx context.Context) error {
	original, err := os.ReadFile(filepath.Join(p.configDir, "central.env"))
	if err != nil {
		return fmt.Errorf("read central settings: %w", err)
	}
	if err := validateHTTPSettings(original); err != nil {
		return err
	}
	if err := execute(ctx, "systemctl", "is-active", "--quiet", centralService); err != nil {
		return fmt.Errorf("the installed central service must be active: %w", err)
	}
	updated := updateCentralTLS(original, publicHTTPListener, "", "")
	if err := p.applyCentralSettings(ctx, original, updated, checkHTTPDashboard); err != nil {
		return err
	}
	listen := netip.MustParseAddrPort(publicHTTPListener)
	fmt.Printf("Dashboard: %s\nRun sudo egressguard login for a one-time code.\n", detectDashboardURL(listen, false))
	return nil
}

func validateHTTPSettings(settings []byte) error {
	if centralSetting(settings, "EGRESSGUARD_TLS_CERT") != "" || centralSetting(settings, "EGRESSGUARD_TLS_KEY") != "" {
		return errors.New("central already uses TLS; changing its listener would disconnect HTTPS nodes")
	}
	return nil
}

func checkHTTPDashboard() error {
	client := &http.Client{Timeout: 5 * time.Second}
	var failures []error
	for _, host := range []string{"127.0.0.1", "::1"} {
		response, err := client.Get("http://" + net.JoinHostPort(host, publicDashboardPort) + "/login")
		if err != nil {
			failures = append(failures, err)
			continue
		}
		response.Body.Close()
		if response.StatusCode == http.StatusOK {
			return nil
		}
		failures = append(failures, fmt.Errorf("dashboard returned %s for %s", response.Status, host))
	}
	return errors.Join(failures...)
}

func (p dashboardAccess) applyCentralSettings(ctx context.Context, original, updated []byte, check func() error) error {
	envFile := filepath.Join(p.configDir, "central.env")
	if err := writeConfigAtomically(envFile, updated, 0600); err != nil {
		return err
	}
	err := execute(ctx, "systemctl", "restart", centralService)
	if err == nil {
		err = check()
	}
	if err == nil {
		return nil
	}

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
