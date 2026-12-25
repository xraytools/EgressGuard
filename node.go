package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

type agent struct {
	dir, key      string
	central       *url.URL
	client        *http.Client
	firewall      *firewall
	ips           []string
	rev           string
	pendingReport bool
}

func (a *agent) request(ctx context.Context, method, path string, body []byte) (*http.Response, error) {
	target := *a.central
	target.Path = strings.TrimRight(target.Path, "/") + path
	req, err := http.NewRequestWithContext(ctx, method, target.String(), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+a.key)
	if method == "GET" && a.rev != "" {
		req.Header.Set("If-None-Match", strconv.Quote(a.rev))
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return a.client.Do(req)
}

func (a *agent) report(ctx context.Context, message string) error {
	if len(message) > 512 {
		message = message[:512]
	}
	body, err := json.Marshal(nodeReport{Revision: a.rev, Error: message})
	if err != nil {
		return err
	}
	response, err := a.request(ctx, "POST", "/v1/report", body)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		return fmt.Errorf("report returned HTTP %d", response.StatusCode)
	}
	return nil
}

func (a *agent) sync(ctx context.Context) error {
	response, err := a.request(ctx, "GET", "/v1/snapshot", nil)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	switch response.StatusCode {
	case http.StatusNotModified:
		if a.rev == "" {
			return fmt.Errorf("unexpected empty revision from central")
		}
		return a.firewall.apply(ctx, a.ips, a.rev)
	case http.StatusOK:
	default:
		return fmt.Errorf("snapshot returned HTTP %d", response.StatusCode)
	}
	payload, err := io.ReadAll(io.LimitReader(response.Body, maxSnapshot+1))
	if err != nil {
		return err
	}
	if len(payload) > maxSnapshot {
		return fmt.Errorf("snapshot exceeds %d bytes", maxSnapshot)
	}
	path, err := stageSnapshot(a.dir, payload)
	if err != nil {
		return err
	}
	defer os.Remove(path)
	ips, rev, err := readSnapshot(path)
	if err != nil {
		return err
	}
	if response.Header.Get("ETag") != strconv.Quote(rev) {
		return fmt.Errorf("snapshot ETag mismatch")
	}
	if err = a.firewall.apply(ctx, ips, rev); err != nil {
		return err
	}
	if err = os.Rename(path, snapshotPath(a.dir)); err != nil {
		if a.rev != "" {
			if restoreErr := a.firewall.apply(ctx, a.ips, a.rev); restoreErr != nil {
				return fmt.Errorf("save new snapshot: %w; restore prior firewall: %v", err, restoreErr)
			}
		}
		return fmt.Errorf("save new snapshot: %w", err)
	}
	a.ips, a.rev = ips, rev
	a.pendingReport = true
	return nil
}

func (a *agent) run(ctx context.Context, interval time.Duration) error {
	ready := false
	if ips, rev, err := readSnapshot(snapshotPath(a.dir)); err == nil {
		if err = a.firewall.apply(ctx, ips, rev); err == nil {
			a.ips, a.rev = ips, rev
			a.pendingReport = true
			if err := notifyReady(); err != nil {
				return err
			}
			ready = true
		} else {
			log.Printf("apply cached policy: %v", err)
		}
	} else if _, statErr := os.Stat(snapshotPath(a.dir)); !os.IsNotExist(statErr) {
		log.Printf("load cached policy: %v", err)
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	priorError := false
	for {
		if err := a.sync(ctx); err != nil {
			log.Printf("sync: %v", err)
			if reportErr := a.report(ctx, err.Error()); reportErr != nil {
				log.Printf("report sync error: %v", reportErr)
			}
			priorError = true
		} else {
			if !ready {
				if err := notifyReady(); err != nil {
					return err
				}
				ready = true
			}
			if a.pendingReport || priorError {
				if err := a.report(ctx, ""); err != nil {
					log.Printf("report applied policy: %v", err)
				} else {
					log.Printf("applied revision %s", a.rev)
					a.pendingReport = false
					priorError = false
				}
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}
