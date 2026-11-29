// Copyright 2026 Paul Meyer
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

// Command garm-reconcile brings a garm controller to a declared state.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/katexochen/garm-reconcile/internal/config"
	"github.com/katexochen/garm-reconcile/internal/garm"
	"github.com/katexochen/garm-reconcile/internal/reconcile"
	"github.com/katexochen/garm-reconcile/internal/sdnotify"
)

const usage = `Usage: garm-reconcile <command> [flags] <desired state file>
       garm-reconcile export [flags]

Commands:
  validate  check the desired state file without contacting garm
  plan      show what apply would change
  apply     create and update what is declared, and with -prune delete the rest
  export    print what garm has as a desired state file

Run "garm-reconcile <command> -h" for the flags of a command.
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)

	app := cli{stdout: os.Stdout, stderr: os.Stderr}
	err := app.run(ctx, os.Args[1:])
	stop()
	if err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, "garm-reconcile:", err)
		os.Exit(exitStatus(err))
	}
}

// exitNoRetry is the exit status for a failure that running again does not
// fix, so that a service manager can tell it from the others. A panic exits
// with 2.
const exitNoRetry = 3

func exitStatus(err error) int {
	if errors.Is(err, reconcile.ErrLoginRejected) || errors.Is(err, reconcile.ErrIncompatible) {
		return exitNoRetry
	}
	return 1
}

type cli struct {
	stdout, stderr io.Writer
	// pollInterval is how often apply checks on the runners it waits for.
	// Zero selects the default.
	pollInterval time.Duration
}

func (c cli) run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		fmt.Fprint(c.stderr, usage)
		return errors.New("missing command")
	}
	switch command, args := args[0], args[1:]; command {
	case "validate":
		return c.validate(args)
	case "plan":
		return c.plan(ctx, args)
	case "apply":
		return c.apply(ctx, args)
	case "export":
		return c.export(ctx, args)
	case "help", "-h", "-help", "--help":
		fmt.Fprint(c.stdout, usage)
		return nil
	default:
		fmt.Fprint(c.stderr, usage)
		return fmt.Errorf("unknown command %q", command)
	}
}

// connection is how to reach garm.
type connection struct {
	url  string
	wait time.Duration
}

func (o *connection) register(fs *flag.FlagSet) {
	fs.StringVar(&o.url, "url", "http://127.0.0.1:9997", "base URL of the garm API")
	fs.DurationVar(&o.wait, "wait", time.Minute, "how long to wait for the garm API to come up")
}

// client returns a client for the API of garm once it is reachable.
func (o *connection) client(ctx context.Context) (*garm.Client, error) {
	client, err := garm.NewClient(o.url)
	if err != nil {
		return nil, fmt.Errorf("-url: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, o.wait)
	defer cancel()
	if err := client.WaitReady(ctx); err != nil {
		return nil, err
	}
	return client, nil
}

// options are the flags plan and apply have in common.
type options struct {
	connection
	prune bool
}

func (o *options) register(fs *flag.FlagSet) {
	o.connection.register(fs)
	fs.BoolVar(&o.prune, "prune", false, "delete what is not declared")
}

// parseFlags parses the flags of a command.
func (c cli) parseFlags(fs *flag.FlagSet, args []string) error {
	// Errors are printed by main, only the help is printed here.
	fs.SetOutput(io.Discard)
	err := fs.Parse(args)
	if errors.Is(err, flag.ErrHelp) {
		fs.SetOutput(c.stderr)
		fs.Usage()
	}
	return err
}

// parse parses the flags of a command and returns the path of the desired
// state file, which is its only argument.
func (c cli) parse(fs *flag.FlagSet, args []string) (string, error) {
	if err := c.parseFlags(fs, args); err != nil {
		return "", err
	}
	if fs.NArg() != 1 {
		return "", errors.New("expected the desired state file as the only argument")
	}
	return fs.Arg(0), nil
}

// prepare parses the arguments of a command that talks to garm, loads the
// desired state and waits for the API to be reachable.
func (c cli) prepare(ctx context.Context, fs *flag.FlagSet, opts *options, args []string) (*config.Config, *garm.Client, error) {
	opts.register(fs)
	path, err := c.parse(fs, args)
	if err != nil {
		return nil, nil, err
	}
	cfg, err := config.Load(path, config.FileSecrets(os.Getenv("CREDENTIALS_DIRECTORY")))
	if err != nil {
		return nil, nil, err
	}
	client, err := opts.client(ctx)
	if err != nil {
		return nil, nil, err
	}
	return cfg, client, nil
}

func (c cli) validate(args []string) error {
	path, err := c.parse(flag.NewFlagSet("validate", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	_, err = config.Load(path, config.PlaceholderSecrets)
	return err
}

func (c cli) plan(ctx context.Context, args []string) error {
	var opts options
	cfg, client, err := c.prepare(ctx, flag.NewFlagSet("plan", flag.ContinueOnError), &opts, args)
	if err != nil {
		return err
	}

	client.ReadOnly()
	changes := 0
	rec := reconcile.New(client, cfg, reconcile.Options{
		DryRun: true,
		Report: func(change reconcile.Change) {
			changes++
			fmt.Fprintln(c.stdout, change)
		},
		Notice: func(msg string) { fmt.Fprintln(c.stderr, msg) },
	})
	err = rec.Ensure(ctx)
	if errors.Is(err, reconcile.ErrNotInitialized) {
		fmt.Fprintln(c.stdout, "garm is not initialized, apply creates everything that is declared")
		return nil
	}
	if err != nil {
		return err
	}
	if opts.prune {
		if err := rec.Prune(ctx); err != nil {
			return err
		}
	}
	if changes == 0 {
		fmt.Fprintln(c.stdout, "garm matches the desired state")
	}
	return nil
}

func (c cli) apply(ctx context.Context, args []string) error {
	var opts options
	var drainTimeout time.Duration
	fs := flag.NewFlagSet("apply", flag.ContinueOnError)
	fs.DurationVar(&drainTimeout, "drain-timeout", 0,
		"how long -prune waits for the jobs on runners of deleted pools, 0 to wait until they finish")
	cfg, client, err := c.prepare(ctx, fs, &opts, args)
	if err != nil {
		return err
	}

	rec := reconcile.New(client, cfg, reconcile.Options{
		Report: func(change reconcile.Change) { fmt.Fprintln(c.stdout, change) },
		Progress: func(msg string) {
			fmt.Fprintln(c.stderr, msg)
			_ = sdnotify.Status(msg)
		},
		Notice:       func(msg string) { fmt.Fprintln(c.stderr, msg) },
		PollInterval: c.pollInterval,
	})
	if err := rec.Ensure(ctx); err != nil {
		return err
	}
	// Garm now serves everything that is declared. Deleting the rest can
	// wait for running jobs, which must not block whoever waits for the
	// service to start.
	if err := sdnotify.Ready(); err != nil {
		return fmt.Errorf("notifying systemd: %w", err)
	}
	if !opts.prune {
		return nil
	}
	if drainTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, drainTimeout)
		defer cancel()
	}
	if err := rec.Prune(ctx); err != nil {
		return err
	}
	// Clear what was reported as being waited for.
	_ = sdnotify.Status("")
	return nil
}

func (c cli) export(ctx context.Context, args []string) error {
	var conn connection
	var username, passwordFile, profileName string
	fs := flag.NewFlagSet("export", flag.ContinueOnError)
	conn.register(fs)
	fs.StringVar(&username, "username", "", "name of the admin user of garm")
	fs.StringVar(&passwordFile, "password-file", "", "file with the password of the admin user")
	fs.StringVar(&profileName, "profile", "",
		"garm-cli profile to use in place of -url, -username and -password-file, which is the active one if none of them is given")
	if err := c.parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("export takes no arguments")
	}

	var password string
	var profile *garm.Profile
	if username != "" || passwordFile != "" {
		if username == "" || passwordFile == "" || profileName != "" {
			return errors.New("export requires both -username and -password-file, or neither to use a garm-cli profile")
		}
		data, err := os.ReadFile(passwordFile)
		if err != nil {
			return fmt.Errorf("-password-file: %w", err)
		}
		password = strings.TrimRight(string(data), "\r\n")
	} else {
		urlSet := false
		fs.Visit(func(f *flag.Flag) { urlSet = urlSet || f.Name == "url" })
		if urlSet {
			return errors.New("-url requires -username and -password-file, a garm-cli profile has its own URL")
		}
		loaded, err := garm.LoadProfile(profileName)
		if err != nil {
			return fmt.Errorf("without -username and -password-file, a garm-cli profile is used: %w", err)
		}
		profile, conn.url = &loaded, loaded.BaseURL
	}

	client, err := conn.client(ctx)
	if err != nil {
		return err
	}
	client.ReadOnly()
	if profile != nil {
		client.SetToken(profile.Token)
	} else if err := reconcile.Login(ctx, client, username, password); err != nil {
		return err
	}
	cfg, refused, err := reconcile.Export(ctx, client, username)
	if profile != nil && garm.IsUnauthorized(err) {
		return fmt.Errorf("garm rejected the token of the garm-cli profile %s, log in again with garm-cli profile login: %w", profile.Name, err)
	}
	if err != nil {
		return err
	}
	state, err := config.Marshal(cfg)
	if err != nil {
		return err
	}
	if _, err := c.stdout.Write(state); err != nil {
		return err
	}
	// Garm takes settings that a state file cannot declare, and keeps some
	// that one requires to itself.
	_, err = config.Parse(state, config.PlaceholderSecrets)
	if err := errors.Join(err, refused); err != nil {
		fmt.Fprintf(c.stderr, "The exported state is not valid as it is:\n%v\n", err)
	}
	return nil
}
