package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"golang.org/x/term"

	"github.com/dusansimic/wabkp/backend/internal/auth"
	"github.com/dusansimic/wabkp/backend/internal/config"
	"github.com/dusansimic/wabkp/backend/internal/db"
)

// setPassword implements "wabkp user set-password --username NAME".
// It creates the user if it does not exist. For an existing user it revokes
// all sessions. The database must be migrated already (run the server or
// "wabkp migrate" once).
func setPassword(args []string) error {
	fs := flag.NewFlagSet("user set-password", flag.ContinueOnError)
	username := fs.String("username", "", "name of the user (required)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *username == "" {
		return errors.New("--username is required")
	}
	password, err := readPassword(os.Stdin, os.Stderr)
	if err != nil {
		return err
	}
	if password == "" {
		return errors.New("password must not be empty")
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	pool, err := db.NewPool(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	svc, err := auth.New(pool, auth.Options{
		SessionTTL: cfg.SessionTTL, IdleTTL: cfg.SessionIdleTTL, CookieSecure: cfg.CookieSecure,
	})
	if err != nil {
		return err
	}
	created, err := svc.SetPassword(ctx, *username, password)
	if err != nil {
		return err
	}
	if created {
		_, _ = fmt.Fprintf(os.Stdout, "user %q created\n", *username)
	} else {
		_, _ = fmt.Fprintf(os.Stdout, "password of user %q changed, all sessions revoked\n", *username)
	}
	return nil
}

// readPassword reads a password. On a terminal it prompts twice without echo.
// Otherwise it reads one line from in.
func readPassword(in *os.File, prompt io.Writer) (string, error) {
	fd := int(in.Fd()) //nolint:gosec // file descriptors fit in int
	if !term.IsTerminal(fd) {
		line, err := bufio.NewReader(in).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return "", fmt.Errorf("read password: %w", err)
		}
		return strings.TrimRight(line, "\r\n"), nil
	}
	_, _ = fmt.Fprint(prompt, "New password: ")
	first, err := term.ReadPassword(fd)
	_, _ = fmt.Fprintln(prompt)
	if err != nil {
		return "", fmt.Errorf("read password: %w", err)
	}
	_, _ = fmt.Fprint(prompt, "Repeat password: ")
	second, err := term.ReadPassword(fd)
	_, _ = fmt.Fprintln(prompt)
	if err != nil {
		return "", fmt.Errorf("read password: %w", err)
	}
	if string(first) != string(second) {
		return "", errors.New("passwords do not match")
	}
	return string(first), nil
}
