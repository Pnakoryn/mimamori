// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/Pnakoryn/mimamori/internal/mcpbridge"
)

const mcpUsage = "usage: mimamori mcp [--url URL | --config path] [--token-file path]"

// cmdMCP implements "mcp": a stdio MCP server that forwards to /mcp of a running service
// (ADR 0005 §4). It never opens the database. The token comes from --token-file or
// MIMAMORI_MCP_TOKEN, never from a flag; the URL from --url, MIMAMORI_MCP_URL or the
// listen address of --config.
func cmdMCP(args []string, stderr io.Writer) error {
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	fs.SetOutput(stderr)
	url := fs.String("url", "", "address of the service (default "+mcpbridge.DefaultURL+", or MIMAMORI_MCP_URL)")
	configPath := fs.String("config", "", "take the address from `listen` of this config file")
	tokenFile := fs.String("token-file", "", "file holding the API token (default: MIMAMORI_MCP_TOKEN)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return errors.New(mcpUsage)
	}
	target := *url
	if target == "" {
		target = os.Getenv("MIMAMORI_MCP_URL")
	}
	if target == "" && *configPath != "" {
		cfg, err := loadConfig(fs, *configPath)
		if err != nil {
			return err
		}
		host, port, err := net.SplitHostPort(cfg.Listen)
		if err != nil {
			return fmt.Errorf("listen %q: %w", cfg.Listen, err)
		}
		if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
			host = "127.0.0.1"
		}
		target = "http://" + net.JoinHostPort(host, port)
	}
	token := os.Getenv("MIMAMORI_MCP_TOKEN")
	if *tokenFile != "" {
		b, err := os.ReadFile(*tokenFile)
		if err != nil {
			return fmt.Errorf("token file: %w", err)
		}
		token = string(b)
	}
	token = strings.TrimSpace(token)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return mcpbridge.Run(ctx, mcpbridge.Options{URL: target, Token: token, Log: stderr})
}
