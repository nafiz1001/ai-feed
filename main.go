// Command ai-feed ranks new RSS and Atom articles against the user's interests
// and sends the best ones by email and Telegram.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// version goes into the User-Agent. A release build sets it with -ldflags "-X main.version=...".
var version = "dev"

type options struct {
	configPath string
	dryRun     bool
	verbose    bool
}

func main() {
	os.Exit(run(os.Args[1:], os.Stderr))
}

// run returns the process exit code: 0 success, 1 failure, 2 wrong usage.
func run(args []string, stderr io.Writer) int {
	opts, err := parseOptions(args, stderr)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		return 2
	}
	if _, err := loadConfig(opts.configPath); err != nil {
		fmt.Fprintln(stderr, "ai-feed:", err)
		return 1
	}
	return 0
}

func parseOptions(args []string, stderr io.Writer) (options, error) {
	var opts options
	fs := flag.NewFlagSet("ai-feed", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&opts.configPath, "config", defaultConfigPath(), "path of the config file")
	fs.BoolVar(&opts.dryRun, "dry-run", false, "print the report, do not send it or write to the database")
	fs.BoolVar(&opts.verbose, "verbose", false, "log each step")
	if err := fs.Parse(args); err != nil {
		return options{}, err
	}
	if fs.NArg() > 0 {
		err := fmt.Errorf("unexpected argument %q", fs.Arg(0))
		fmt.Fprintln(stderr, "ai-feed:", err)
		return options{}, err
	}
	return opts, nil
}

func defaultConfigPath() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "config.json"
	}
	return filepath.Join(dir, "ai-feed", "config.json")
}
