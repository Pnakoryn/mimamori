// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"
)

// healthcheckTimeout bounds the probe; below the timeout of the image's HEALTHCHECK.
const healthcheckTimeout = 5 * time.Second

// storedListen is the listen address the configuration (file and environment) holds now:
// the address serve binds at its next start. listen is a bootstrap key, so the database
// has no say in it.
func storedListen(fs *flag.FlagSet, configPath string) (string, error) {
	c, err := loadConfig(fs, configPath)
	if err != nil {
		return "", err
	}
	return c.Listen, nil
}

// localURL is the address of the service with that listen address, as reached from the same
// host: a wildcard host becomes loopback.
func localURL(listen string) (string, error) {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return "", fmt.Errorf("listen %q: %w", listen, err)
	}
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port), nil
}

// cmdHealthcheck implements "healthcheck": it succeeds when GET /healthz of the local service
// answers 200. It reads the configuration only; the database is not opened.
func cmdHealthcheck(args []string, stderr io.Writer) error {
	fs := flag.NewFlagSet("healthcheck", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := addConfigFlag(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := noStrayArgs(fs, "usage: mimamori healthcheck [--config path]"); err != nil {
		return err
	}
	listen, err := storedListen(fs, *configPath)
	if err != nil {
		return err
	}
	base, err := localURL(listen)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), healthcheckTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/healthz", nil)
	if err != nil {
		return err
	}
	// No proxy from the environment: the service is on this host.
	tr := &http.Transport{DisableKeepAlives: true}
	resp, err := (&http.Client{Transport: tr}).Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s/healthz answered %s", base, resp.Status)
	}
	return nil
}
