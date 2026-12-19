package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/llm"
	"github.com/nitpick-oss/nitpick/internal/login"
	"github.com/nitpick-oss/nitpick/internal/observability"
)

// loginEnv is what the login commands touch outside the process, so a test can sign in
// against a fake server with no keystore, no browser and no real configuration.
type loginEnv struct {
	out    io.Writer
	client *login.Client
	store  *login.Store
	open   func(address string) error
	// configPath is the user-level file, and whether this run may use one.
	configPath func() (string, bool)
	hostname   func() string
	now        func() time.Time
	// obsKeys keeps the Investigation key a sign-in returns; getenv is how a key source is resolved.
	obsKeys *observability.Keys
	getenv  func(string) string
}

func defaultLoginEnv(out io.Writer) *loginEnv {
	return &loginEnv{
		out:        out,
		client:     login.NewClient(),
		store:      login.NewStore(llm.Keystore{}, login.DefaultDir()),
		open:       login.OpenBrowser,
		configPath: func() (string, bool) { return config.UserConfigPath(nil) },
		hostname: func() string {
			h, _ := os.Hostname()
			return h
		},
		now:     time.Now,
		obsKeys: observability.NewKeys(llm.Keystore{}, config.UserConfigDir(nil)),
		getenv:  os.Getenv,
	}
}

// runLogin signs this machine in to a nitpick server, or, with a word first, reports on
// the sign-in or writes the workflow that uses it.
func runLogin(ctx context.Context, args []string) error {
	env := defaultLoginEnv(os.Stdout)
	if len(args) > 0 {
		switch args[0] {
		case "status":
			return env.status(args[1:])
		case "workflow":
			return env.workflow(args[1:])
		}
	}
	return env.signIn(ctx, args)
}

func (e *loginEnv) printf(format string, a ...any) { _, _ = fmt.Fprintf(e.out, format, a...) }

func loginFlags(name string, out io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(out)
	return fs
}

// configuredServer is the address a person last signed in to, from their user-level file.
func (e *loginEnv) configuredServer() string {
	if path, ok := e.configPath(); ok {
		return config.ReadServerURL(path)
	}
	return ""
}

func (e *loginEnv) signIn(ctx context.Context, args []string) error {
	fs := loginFlags("login", os.Stderr)
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "Usage: nitpick login -url ADDRESS [flags]\n\n"+
			"Signs this machine in to a nitpick server. It shows a code, you approve it in a browser\n"+
			"where you are already signed in to the server, and this machine receives tokens of its\n"+
			"own for the notary and insights. Afterwards 'nitpick review' uses both with no flags.\n\n"+
			"Other forms:\n  nitpick login status [-url ADDRESS]\n  nitpick login workflow [flags]\n\nFlags:")
		fs.PrintDefaults()
	}
	var (
		address   = fs.String("url", "", "the server to sign in to, such as https://np.example.com")
		name      = fs.String("name", "nitpick login", "the name shown to whoever approves the request")
		noBrowser = fs.Bool("no-browser", false, "print the address and do not try to open it")
		noConfig  = fs.Bool("no-config", false, "keep the credential but do not write server.url to the user-level configuration")
		noObs     = fs.Bool("no-observability", false, "do not turn on Investigation tracing when the server offers a key for it")
	)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q; the server is given with -url", fs.Arg(0))
	}
	server, err := config.NormalizeServerURL(*address)
	if err != nil {
		if *address == "" {
			return errors.New("give the server to sign in to with -url, for example: nitpick login -url https://np.example.com")
		}
		return err
	}
	configFile := ""
	if !*noConfig {
		path, ok := e.configPath()
		if !ok {
			return errors.New("the user-level configuration is switched off here (CI, or NITPICK_NO_USER_CONFIG), so there is nowhere to record the server.\n" +
				"Name a file with NITPICK_USER_CONFIG, or pass -no-config to keep only the credential")
		}
		configFile = path
	}

	code, err := e.client.Start(ctx, server, *name, e.hostname())
	if errors.Is(err, login.ErrNotEnabled) {
		return fmt.Errorf("%s does not offer sign-in from the command line.\nAsk whoever runs it to add the device component, or have them make you tokens on its Tokens page", server)
	}
	if err != nil {
		return err
	}
	e.printf("Open this address in a browser where you are signed in to %s:\n\n  %s\n\n", server, code.VerifyURL)
	e.printf("Check that the code on the page is %s, then approve it.\n", code.UserCode)
	if !*noBrowser {
		_ = e.open(code.VerifyURL)
	}
	e.printf("Waiting for approval (the code expires in %s). Press Ctrl-C to cancel.\n", code.ExpiresIn.Round(time.Minute))

	result, err := e.client.Poll(ctx, server, code)
	switch {
	case errors.Is(err, login.ErrDenied):
		return errors.New("the request was denied. Nothing was changed")
	case errors.Is(err, login.ErrExpired):
		return errors.New("the code expired before it was approved. Run nitpick login again")
	case errors.Is(err, context.Canceled):
		return errors.New("cancelled. Nothing was changed")
	case err != nil:
		return err
	}

	creds := login.CredentialsFrom(server, result, e.now())
	where, err := e.store.Save(creds)
	if err != nil {
		return fmt.Errorf("you were approved, but the credential could not be kept: %w", err)
	}
	e.printf("\nSigned in to %s as %s.\n", server, result.ApprovedBy)
	e.printf("  tokens kept in %s", where)
	if creds.ExpiresAt != nil {
		e.printf(", valid until %s", creds.ExpiresAt.Local().Format("2006-01-02"))
	}
	e.printf("\n")
	if configFile != "" {
		if err := config.SetServerURL(configFile, server); err != nil {
			return fmt.Errorf("you are signed in, but server.url could not be written to %s: %w\nPass -notary and -insights yourself, or fix the file and run this again", configFile, err)
		}
		e.printf("  server.url set in %s\n", configFile)
		if creds.Gateway != "" {
			switch wrote, err := config.EnableServerGateway(configFile); {
			case err != nil:
				return fmt.Errorf("you are signed in, but server.gateway could not be written to %s: %w", configFile, err)
			case wrote:
				e.printf("  server.gateway set: model requests now go through %s, which holds the provider keys\n", server)
				e.printf("  (a model with its own api_key_env, base_url or credential_command keeps using it; set server.gateway: false to use your own keys everywhere)\n")
			default:
				e.printf("  server.gateway is already set in %s, so it was left as it is\n", configFile)
			}
		}
		if !*noObs {
			e.enableInvestigation(ctx, result, configFile)
		}
		e.printf("\n'nitpick review' now replays and records on the notary and reports to insights here.\n")
	} else {
		e.printf("\nserver.url was not written, so pass -notary %s and -insights %s to use them.\n", server, server)
	}
	e.printf("To use the same server from CI, run: nitpick login workflow\n")
	return nil
}

// enableInvestigation turns tracing on with the key a sign-in returned. It never
// fails the sign-in: the machine is already signed in, so a problem here is
// said in a line and the fix is the command that does the same by hand. A
// person who already sends traces somewhere else keeps that choice.
func (e *loginEnv) enableInvestigation(ctx context.Context, result login.Result, configFile string) {
	tok, ok := result.Token("investigation")
	if !ok || tok.Secret == "" || tok.URL == "" {
		return
	}
	if cur, err := config.ReadObservability(configFile); err == nil && cur.Enabled && cur.Exporter != config.ExporterInvestigation {
		e.printf("  Investigation offered a tracing key, but tracing already goes to the %s exporter, so it was left as it is\n", cur.Exporter)
		e.printf("  (to switch: nitpick observability enable -url %s -key-stdin)\n", tok.URL)
		return
	}
	res, err := observability.Enable(ctx, e.obsKeys, e.getenv, observability.EnableOptions{
		URL: tok.URL, Key: tok.Secret, ConfigPath: configFile,
	})
	if err != nil {
		e.printf("  warning: Investigation tracing was not turned on: %v\n", err)
		e.printf("  (to try again: nitpick observability enable -url %s -key-stdin)\n", tok.URL)
		return
	}
	e.printf("  Investigation tracing on for %s, key kept in %s\n", res.URL, res.Stored)
}

func (e *loginEnv) status(args []string) error {
	fs := loginFlags("login status", os.Stderr)
	address := fs.String("url", "", "the server to report on (default: the one in your configuration)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	raw := *address
	if raw == "" {
		raw = e.configuredServer()
	}
	if raw == "" {
		e.printf("Not signed in to any server. Run: nitpick login -url https://your-server\n")
		return nil
	}
	server, err := config.NormalizeServerURL(raw)
	if err != nil {
		return err
	}
	creds, where, ok, err := e.store.LoadWhere(context.Background(), server)
	if err != nil {
		return err
	}
	if !ok {
		e.printf("Not signed in to %s. Run: nitpick login -url %s\n", server, server)
		return nil
	}
	e.printf("Server:     %s\nApproved by: %s\nStored in:   %s\n", server, creds.ApprovedBy, where)
	for _, t := range []struct{ what, have string }{{"notary", creds.Notary}, {"insights", creds.Insights}, {"gateway", creds.Gateway}} {
		state := "no token"
		if t.have != "" {
			state = "token held"
		}
		e.printf("  %-9s %s\n", t.what, state)
	}
	switch {
	case creds.ExpiresAt == nil:
		e.printf("Expires:     never\n")
	case creds.Expired(e.now()):
		e.printf("Expired:     %s. Run: nitpick login -url %s\n", creds.ExpiresAt.Local().Format("2006-01-02"), server)
	default:
		e.printf("Expires:     %s\n", creds.ExpiresAt.Local().Format("2006-01-02"))
	}
	return nil
}

func (e *loginEnv) workflow(args []string) error {
	fs := loginFlags("login workflow", os.Stderr)
	var (
		repo     = fs.String("repo", ".", "the repository to write .github/workflows/nitpick.yml in")
		address  = fs.String("url", "", "the server the workflow uses (default: the one in your configuration)")
		audience = fs.String("oidc-audience", "", "authenticate to the server (notary, insights, and gateway) with the job's GitHub Actions identity token for this audience")
		gateway  = fs.Bool("gateway", false, "route model requests through the server's LLM gateway instead of a repository LLM_API_KEY secret")
		force    = fs.Bool("force", false, "replace an existing nitpick.yml")
		toStdout = fs.Bool("stdout", false, "print the workflow and write nothing")
	)
	if err := fs.Parse(args); err != nil {
		return err
	}
	raw := *address
	if raw == "" {
		raw = e.configuredServer()
	}
	server, err := config.NormalizeServerURL(raw)
	if err != nil {
		if raw == "" {
			return errors.New("give the server with -url, or run nitpick login first")
		}
		return err
	}
	opts := login.WorkflowOptions{
		Server:       server,
		OIDCAudience: strings.TrimSpace(*audience),
		Gateway:      *gateway,
	}

	if *toStdout {
		e.printf("%s", login.Workflow(opts))
		return nil
	}
	path := filepath.Join(*repo, ".github", "workflows", "nitpick.yml")
	if _, err := os.Stat(path); err == nil && !*force {
		e.printf("%s already exists, so it was not changed.\nAdd these lines to its nitpick step's `with:` block:\n\n%s", path, login.Snippet(opts))
		if opts.OIDCAudience != "" {
			e.printf("\nEnsure the workflow grants `permissions: id-token: write` so GitHub Actions can mint OIDC tokens.\n")
		}
		e.printf("\n")
	} else {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(path, []byte(login.Workflow(opts)), 0o644); err != nil {
			return err
		}
		e.printf("Wrote %s\n\n", path)
	}
	secrets := login.Secrets(opts)
	if len(secrets) == 0 {
		e.printf("No repository secrets are needed: GitHub Actions OIDC authenticates notary, insights, and gateway.\n")
	} else {
		e.printf("Add these as repository secrets (Settings, Secrets and variables, Actions):\n")
		for _, s := range secrets {
			e.printf("  %s\n", s)
		}
	}
	if opts.OIDCAudience == "" {
		e.printf("\nMake the server tokens on %s/ui/admin/tokens: insights with role write, and\nnotary with role authoritative (or provisional, which cannot replace a finished record).\n", server)
		e.printf("The tokens nitpick login gave this machine are yours alone: do not copy them into a secret.\n")
	} else {
		repoSlug := gitRemoteRepo(*repo)
		if repoSlug == "" {
			repoSlug = "OWNER/REPO"
		}
		rules := []string{
			fmt.Sprintf("notary:provisional:repo:%s:*", repoSlug),
			fmt.Sprintf("insights:write:repo:%s:*", repoSlug),
		}
		if opts.Gateway {
			rules = append(rules, fmt.Sprintf("gateway:use:repo:%s:*", repoSlug))
		}
		e.printf("\nConfigure nitpick-server to trust this repository's OIDC tokens (audience %s):\n\n", opts.OIDCAudience)
		e.printf("In server.yaml (or Helm oidc.allow):\n")
		e.printf("  oidc:\n    audience: %s\n    allow:\n", opts.OIDCAudience)
		for _, r := range rules {
			e.printf("      - %q\n", r)
		}
		e.printf("\nOr as nitpick-server flags:\n  -oidc-audience=%s", opts.OIDCAudience)
		for _, r := range rules {
			e.printf(" \\\n  -oidc-allow='%s'", r)
		}
		e.printf("\n\nCheck whether the repository uses an immutable subject prefix:\n  gh api repos/%s/actions/oidc/customization/sub\n"+
			"A rule on the plain name matches nothing if the repository uses an immutable subject prefix, and the server refuses without saying so.\n", repoSlug)
	}
	return nil
}

// runLogout forgets the credential for a server, and the server.url that pointed at it.
func runLogout(args []string) error {
	return defaultLoginEnv(os.Stdout).logout(args)
}

func (e *loginEnv) logout(args []string) error {
	fs := loginFlags("logout", os.Stderr)
	var (
		address    = fs.String("url", "", "the server to sign out of (default: the one in your configuration)")
		keepConfig = fs.Bool("keep-config", false, "leave server.url and server.gateway in the user-level configuration")
	)
	if err := fs.Parse(args); err != nil {
		return err
	}
	raw := *address
	if raw == "" {
		raw = e.configuredServer()
	}
	if raw == "" {
		return errors.New("give the server to sign out of with -url")
	}
	server, err := config.NormalizeServerURL(raw)
	if err != nil {
		return err
	}
	where, err := e.store.Delete(server)
	if err != nil {
		return err
	}
	if where.Keyring || where.File != "" {
		e.printf("Removed the credential for %s from %s.\n", server, where)
	} else {
		e.printf("There was no credential for %s on this machine.\n", server)
	}
	if !*keepConfig {
		if path, ok := e.configPath(); ok {
			if removed, err := config.ClearServerURL(path, server); err != nil {
				return err
			} else if removed {
				e.printf("Removed server.url from %s.\n", path)
			}
		}
	}
	e.printf("The tokens still work until someone revokes them on the server's Tokens page.\n")
	return nil
}
