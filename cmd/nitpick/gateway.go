package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/llm"
	"github.com/nitpick-oss/nitpick/internal/login"
)

// gatewayEnv is what the gateway commands touch outside the process.
type gatewayEnv struct {
	out        io.Writer
	http       *http.Client
	store      *login.Store
	configPath func() (string, bool)
	now        func() time.Time
}

func defaultGatewayEnv(out io.Writer) *gatewayEnv {
	return &gatewayEnv{
		out: out,
		http: &http.Client{
			Timeout:       20 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		store:      openStore(),
		configPath: func() (string, bool) { return config.UserConfigPath(nil) },
		now:        time.Now,
	}
}

func runGateway(ctx context.Context, args []string) error {
	env := defaultGatewayEnv(os.Stdout)
	if len(args) == 0 {
		return errors.New("usage: nitpick gateway status | nitpick gateway request -window day -amount 25 [-note TEXT]")
	}
	switch args[0] {
	case "-h", "-help", "--help":
		env.printf("Usage: nitpick gateway <command>\n\nCommands:\n  status    your spend against the server's caps, and the models you may call\n  request   ask an administrator for more room in a budget\n\nRun a command with -h for its flags.\n")
		return nil
	case "status":
		return env.status(ctx, args[1:])
	case "request":
		return env.request(ctx, args[1:])
	}
	return fmt.Errorf("unknown gateway command %q; the commands are status and request", args[0])
}

func (e *gatewayEnv) printf(format string, a ...any) { _, _ = fmt.Fprintf(e.out, format, a...) }

// session finds the server this machine signed in to and the gateway token the sign-in made.
func (e *gatewayEnv) session(address string) (login.Credentials, error) {
	raw := address
	if raw == "" {
		if path, ok := e.configPath(); ok {
			raw = config.ReadServerURL(path)
		}
	}
	if raw == "" {
		return login.Credentials{}, errors.New("not signed in to any server. Run: nitpick login -url https://your-server")
	}
	server, err := config.NormalizeServerURL(raw)
	if err != nil {
		return login.Credentials{}, err
	}
	creds, ok, err := e.store.Load(context.Background(), server)
	switch {
	case err != nil:
		return login.Credentials{}, err
	case !ok:
		return login.Credentials{}, fmt.Errorf("not signed in to %s. Run: nitpick login -url %s", server, server)
	case creds.Expired(e.now()):
		return login.Credentials{}, fmt.Errorf("the sign-in to %s has expired. Run: nitpick login -url %s", server, server)
	case creds.Gateway == "":
		return login.Credentials{}, fmt.Errorf("the sign-in to %s has no gateway token: its gateway may be off. Ask whoever runs it, then run: nitpick login -url %s", server, server)
	}
	return creds, nil
}

// call sends one gateway request and decodes the answer. A refusal is returned as the
// server's own words, which already say what to do.
func (e *gatewayEnv) call(ctx context.Context, creds login.Credentials, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, creds.Server+"/v1/gateway"+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+creds.Gateway)
	req.Header.Set("Content-Type", "application/json")
	resp, err := e.http.Do(req)
	if err != nil {
		return fmt.Errorf("could not reach %s: %w", creds.Server, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var e struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(raw, &e) == nil && e.Error.Message != "" {
			return fmt.Errorf("%s: %s", creds.Server, e.Error.Message)
		}
		return fmt.Errorf("%s answered %d", creds.Server, resp.StatusCode)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("%s sent an answer this version cannot read: %w", creds.Server, err)
	}
	return nil
}

type standingView struct {
	Person  string `json:"person"`
	Budgets []struct {
		Scope     string    `json:"scope"`
		Window    string    `json:"window"`
		LimitUSD  float64   `json:"limit_usd"`
		RaisedUSD float64   `json:"raised_usd"`
		SpentUSD  float64   `json:"spent_usd"`
		HeldUSD   float64   `json:"held_usd"`
		LeftUSD   float64   `json:"left_usd"`
		ResetsAt  time.Time `json:"resets_at"`
	} `json:"budgets"`
}

func (e *gatewayEnv) status(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("gateway status", flag.ContinueOnError)
	address := fs.String("url", "", "the server to ask (default: the one in your configuration)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	creds, err := e.session(*address)
	if err != nil {
		return err
	}
	var st standingView
	if err := e.call(ctx, creds, http.MethodGet, "/standing", nil, &st); err != nil {
		return err
	}
	var models struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := e.call(ctx, creds, http.MethodGet, "/models", nil, &models); err != nil {
		return err
	}
	e.printf("Server: %s\nYou:    %s\n\n", creds.Server, st.Person)
	if len(st.Budgets) == 0 {
		e.printf("No spend cap applies to you.\n")
	}
	for _, b := range st.Budgets {
		who := "yours"
		if b.Scope == "server" {
			who = "the server's"
		}
		e.printf("  %-5s %-12s $%.2f of $%.2f spent", b.Window, who, b.SpentUSD+b.HeldUSD, b.LimitUSD)
		if b.RaisedUSD > 0 {
			e.printf(" (includes $%.2f raised)", b.RaisedUSD)
		}
		e.printf(", $%.2f left, resets %s\n", b.LeftUSD, b.ResetsAt.UTC().Format("2006-01-02 15:04 UTC"))
	}
	e.printf("\n%d model(s) may be called", len(models.Data))
	for i, m := range models.Data {
		if i == 0 {
			e.printf(": ")
		} else {
			e.printf(", ")
		}
		if i == 8 {
			e.printf("and %d more", len(models.Data)-8)
			break
		}
		e.printf("%s", m.ID)
	}
	e.printf("\n")
	return nil
}

func (e *gatewayEnv) request(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("gateway request", flag.ContinueOnError)
	var (
		address = fs.String("url", "", "the server to ask (default: the one in your configuration)")
		window  = fs.String("window", "", "which budget you need more room in: hour, day, week or month")
		amount  = fs.String("amount", "", "how many dollars more you are asking for")
		note    = fs.String("note", "", "why, for the administrator who answers")
	)
	if err := fs.Parse(args); err != nil {
		return err
	}
	want, err := strconv.ParseFloat(strings.TrimPrefix(strings.TrimSpace(*amount), "$"), 64)
	if err != nil || want <= 0 {
		return errors.New("give the dollars you are asking for with -amount, for example: nitpick gateway request -window day -amount 25 -note 'release week'")
	}
	if *window == "" {
		return errors.New("say which budget with -window: hour, day, week or month")
	}
	creds, err := e.session(*address)
	if err != nil {
		return err
	}
	var made struct {
		ID uint `json:"id"`
	}
	body := map[string]any{"window": *window, "want_usd": want, "note": *note}
	if err := e.call(ctx, creds, http.MethodPost, "/requests", body, &made); err != nil {
		return err
	}
	e.printf("Asked %s for $%.2f more in your %s budget (request %d).\nAn administrator will approve or deny it. Check with: nitpick gateway status\n", creds.Server, want, *window, made.ID)
	return nil
}

// refusalAdvice is the line added under a budget refusal at the end of a run, so the person
// sees the server's words and the way on without reading a stack of retries.
func refusalAdvice(err error) (string, bool) {
	r, ok := llm.AsBudgetRefusal(err)
	if !ok {
		return "", false
	}
	return r.Error(), true
}
