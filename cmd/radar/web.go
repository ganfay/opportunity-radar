package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"

	"github.com/ganfay/opportunity-radar/internal/secrets"
	"github.com/ganfay/opportunity-radar/internal/store"
	"github.com/ganfay/opportunity-radar/internal/web"
)

const webHashKey = "WEB_PASSWORD_HASH"

// webCmd: radar web [-addr A] [-trust-proxy]
func webCmd(ctx context.Context, st *store.Store, args []string) error {
	fs := flag.NewFlagSet("web", flag.ContinueOnError)
	addr := fs.String("addr", "127.0.0.1:8090", "listen address")
	trust := fs.Bool("trust-proxy", false, "take the client address from X-Forwarded-For (only behind your own proxy)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return usage()
	}
	sec, err := secrets.Load(secrets.DefaultPath())
	if err != nil {
		return err
	}
	hash, err := sec.Get(webHashKey)
	if err != nil {
		return fmt.Errorf("%w (make it with: radar web passwd)", err)
	}
	svc, err := newService(st)
	if err != nil {
		return err
	}
	h, err := web.New(web.Config{Service: svc, PasswordHash: hash.Value(), TrustProxy: *trust})
	if err != nil {
		return err
	}
	if host, _, err := net.SplitHostPort(*addr); err == nil {
		if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			fmt.Fprintln(os.Stderr, "web: this address is reachable from the network; login needs HTTPS in front")
		}
	}
	fmt.Printf("web: http://%s\n", *addr)
	return web.Serve(ctx, *addr, h)
}

// webPasswd reads a password and prints the line for secrets.env. It stores nothing.
func webPasswd() error {
	if info, err := os.Stdin.Stat(); err == nil && info.Mode()&os.ModeCharDevice != 0 {
		fmt.Fprint(os.Stderr, "New password (hidden): ")
		if err := stty("-echo"); err != nil {
			return fmt.Errorf("cannot hide the input: %w", err)
		}
		sig := make(chan os.Signal, 1) // Ctrl+C must not leave the terminal without echo
		signal.Notify(sig, os.Interrupt, syscall.SIGTERM, syscall.SIGQUIT, syscall.SIGHUP)
		signal.Ignore(syscall.SIGTSTP) // Ctrl+Z would leave it so too
		go func() {
			<-sig
			_ = stty("echo")
			os.Exit(130)
		}()
		defer func() { _ = stty("echo") }()
	}
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && line == "" {
		return fmt.Errorf("no password on stdin")
	}
	hash, err := web.HashPassword(strings.TrimRight(line, "\r\n"))
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "\nPut this line into %s:\n", secrets.DefaultPath())
	fmt.Printf("%s=%s\n", webHashKey, hash)
	return nil
}

func stty(arg string) error {
	c := exec.Command("stty", arg)
	c.Stdin = os.Stdin
	return c.Run()
}
