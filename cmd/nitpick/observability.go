package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/llm"
	"github.com/nitpick-oss/nitpick/internal/observability"
)

// obsEnv is what the observability commands touch outside the process, so a
// test runs them against a temp directory, a fake keystore and a pipe.
type obsEnv struct {
	out, errOut io.Writer
	in          io.Reader
	keys        *observability.Keys
	configPath  func() (string, bool)
	getenv      func(string) string
}

func defaultObsEnv() *obsEnv {
	return &obsEnv{
		out: os.Stdout, errOut: os.Stderr, in: os.Stdin,
		keys:       observability.NewKeys(llm.Keystore{}, config.UserConfigDir(nil)),
		configPath: func() (string, bool) { return config.UserConfigPath(nil) },
		getenv:     os.Getenv,
	}
}

func runObservability(ctx context.Context, args []string) error {
	return defaultObsEnv().run(ctx, args)
}

func (e *obsEnv) printf(format string, a ...any) { _, _ = fmt.Fprintf(e.out, format, a...) }

func (e *obsEnv) run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: nitpick observability enable|status|disable")
	}
	switch args[0] {
	case "-h", "-help", "--help", "help":
		e.usage()
		return flag.ErrHelp
	case "enable":
		return e.enable(ctx, args[1:])
	case "status":
		return e.status(ctx, args[1:])
	case "disable":
		return e.disable(args[1:])
	}
	return fmt.Errorf("unknown observability command %q; use enable, status or disable", args[0])
}

func (e *obsEnv) usage() {
	_, _ = fmt.Fprintln(e.errOut, "Usage: nitpick observability enable|status|disable\n\n"+
		"  enable   -url URL [-key-stdin | -key-env NAME | -key-file PATH] [-service-name NAME] [-no-content]\n"+
		"  status   show whether tracing is on and which source supplies the key\n"+
		"  disable  turn tracing off and delete the stored key\n\n"+
		"Run \"nitpick observability <command> -h\" for a command's flags.")
}

func (e *obsEnv) flags(name string) *flag.FlagSet {
	fs := flag.NewFlagSet("observability "+name, flag.ContinueOnError)
	fs.SetOutput(e.errOut)
	return fs
}

func (e *obsEnv) userFile() (string, error) {
	path, ok := e.configPath()
	if !ok {
		return "", errors.New("the user-level configuration is switched off here (CI, or NITPICK_NO_USER_CONFIG); name a file with NITPICK_USER_CONFIG")
	}
	return path, nil
}

func (e *obsEnv) enable(ctx context.Context, args []string) error {
	fs := e.flags("enable")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "Usage: nitpick observability enable -url URL [-key-stdin | -key-env NAME | -key-file PATH] [flags]\n\n"+
			"Sends a trace of each review to an Investigation server. With -key-stdin the key is read\n"+
			"from standard input and kept in the system keystore; it is never taken from an argument.\n\nFlags:")
		fs.PrintDefaults()
	}
	var (
		address   = fs.String("url", "", "the Investigation server, such as https://investigation.example.com")
		keyStdin  = fs.Bool("key-stdin", false, "read the key from standard input and keep it in the keystore")
		keyEnv    = fs.String("key-env", "", "name of the environment variable that holds the key")
		keyFile   = fs.String("key-file", "", "path of a file that holds the key; only you may read it")
		service   = fs.String("service-name", "", "the service.name the traces carry (default nitpick)")
		noContent = fs.Bool("no-content", false, "send metadata only, not prompts and model outputs")
	)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return errors.New("unexpected argument; the server is given with -url and the key with -key-stdin, -key-env or -key-file")
	}
	path, err := e.userFile()
	if err != nil {
		return err
	}
	opts := observability.EnableOptions{
		URL: *address, KeyEnv: strings.TrimSpace(*keyEnv), KeyFile: strings.TrimSpace(*keyFile),
		ServiceName: strings.TrimSpace(*service), ConfigPath: path,
	}
	if *noContent {
		off := false
		opts.CaptureContent = &off
	}
	if *keyStdin {
		if opts.Key, err = readKey(e.in); err != nil {
			return err
		}
	}
	res, err := observability.Enable(ctx, e.keys, e.getenv, opts)
	if err != nil {
		return err
	}
	e.printf("Investigation tracing is on for %s.\n", res.URL)
	if res.Stored != "" {
		e.printf("  key kept in %s\n", res.Stored)
	}
	e.printf("  settings written to %s\n", path)
	if res.KeyReady {
		e.printf("  key source: %s\n", res.Source)
	} else {
		e.printf("  warning: the key does not resolve yet; %s\n", res.Warning)
	}
	return nil
}

// readKey reads one key from r. A pipe or a redirect supplies it; there is no
// prompt, so a key never passes through argv or shell history.
func readKey(r io.Reader) (string, error) {
	data, err := io.ReadAll(io.LimitReader(r, 4097))
	if err != nil {
		return "", errors.New("could not read the key from standard input")
	}
	if len(data) > 4096 {
		return "", errors.New("the key on standard input is too large to be a key")
	}
	key := strings.TrimSpace(string(data))
	if key == "" {
		return "", errors.New("standard input held no key; pipe it in, for example: pbpaste | nitpick observability enable -url URL -key-stdin")
	}
	return key, nil
}

func (e *obsEnv) status(ctx context.Context, args []string) error {
	fs := e.flags("status")
	if err := fs.Parse(args); err != nil {
		return err
	}
	path, err := e.userFile()
	if err != nil {
		return err
	}
	cfg, err := config.ReadObservability(path)
	if err != nil {
		return err
	}
	if !cfg.Enabled {
		e.printf("Tracing is off. Turn it on with: nitpick observability enable -url URL -key-stdin\n")
		return nil
	}
	if cfg.Exporter != config.ExporterInvestigation {
		e.printf("Tracing is on with the %s exporter, which this command does not report on.\n", cfg.Exporter)
		return nil
	}
	capture := "prompts and outputs included"
	if !cfg.CaptureContent {
		capture = "metadata only"
	}
	e.printf("Tracing is on.\n  url:          %s\n  service name: %s\n  capture:      %s\n", cfg.Investigation.URL, cfg.ServiceName, capture)
	if err := cfg.Validate(); err != nil {
		return err
	}
	res, err := observability.ResolveKey(ctx, cfg.Investigation, e.getenv, e.keys)
	if err != nil {
		e.printf("  key source:   none\n")
		return err
	}
	e.printf("  key source:   %s (%s)\n", res.Source, res.Detail)
	return nil
}

func (e *obsEnv) disable(args []string) error {
	if err := e.flags("disable").Parse(args); err != nil {
		return err
	}
	path, err := e.userFile()
	if err != nil {
		return err
	}
	res, err := observability.Disable(e.keys, path)
	if err != nil {
		return err
	}
	if res.ConfigChanged {
		e.printf("Tracing is off; %s was updated.\n", path)
	} else {
		e.printf("Tracing was already off.\n")
	}
	if res.KeyRemoved {
		e.printf("The stored key for %s was removed.\n", res.URL)
	}
	return nil
}
