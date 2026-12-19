package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/nitpick-oss/nitpick/internal/database"
	"github.com/nitpick-oss/nitpick/internal/server/users"
)

type stringListFlag []string

func (s *stringListFlag) String() string { return strings.Join(*s, ",") }

func (s *stringListFlag) Set(v string) error {
	for _, part := range strings.Split(v, ",") {
		if part = strings.TrimSpace(part); part != "" {
			*s = append(*s, part)
		}
	}
	return nil
}

// runInvite handles `nitpick-server invite`, creating a single-use invite token
// directly in the database so an operator can bootstrap an admin or invite a
// teammate from the command line.
func runInvite(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("nitpick-server invite", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		dbURL     string
		username  string
		email     string
		note      string
		publicURL string
		days      int
		roles     stringListFlag
	)
	fs.StringVar(&dbURL, "database-url", os.Getenv("NITPICK_DATABASE_URL"), "database URL, postgres:// or mysql:// (default $NITPICK_DATABASE_URL)")
	fs.StringVar(&username, "username", "", "optional username to lock for local password signup")
	fs.StringVar(&email, "email", "", "optional email address for the invited user")
	fs.StringVar(&note, "note", "", "optional administrator note")
	fs.StringVar(&publicURL, "public-url", "", "optional public server URL (for example https://np.example.com) to print a full link")
	fs.IntVar(&days, "expires-days", users.DefaultInviteDays, "days until the invite expires")
	fs.Var(&roles, "role", "role to grant when the invite is redeemed (repeatable or comma-separated)")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if dbURL == "" {
		_, _ = fmt.Fprintln(stderr, "nitpick-server invite: -database-url or NITPICK_DATABASE_URL is required")
		return 2
	}
	if len(roles) == 0 {
		_, _ = fmt.Fprintln(stderr, "nitpick-server invite: give at least one -role (for example -role admin or -role insights)")
		return 2
	}
	knownRoles := map[string]bool{
		"admin":         true,
		"insights":      true,
		"authoritative": true,
		"provisional":   true,
		"read":          true,
	}
	for _, r := range roles {
		if !knownRoles[r] {
			_, _ = fmt.Fprintf(stderr, "nitpick-server invite: unknown role %q (known roles: admin, insights, authoritative, provisional, read)\n", r)
			return 2
		}
	}

	db, err := database.Open(ctx, dbURL)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "nitpick-server invite:", err)
		return 1
	}
	defer func() { _ = db.Close() }()

	if err := db.Migrate(ctx, users.Models()...); err != nil {
		_, _ = fmt.Fprintln(stderr, "nitpick-server invite:", err)
		return 1
	}

	store := users.NewStore(db)
	inv, token, err := store.CreateInvite(ctx, users.NewInviteRequest{
		Username:      username,
		Email:         email,
		Roles:         roles,
		Note:          note,
		ExpiresInDays: days,
	}, "cli")
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "nitpick-server invite:", err)
		return 1
	}

	path := "/auth/invite/" + token
	link := path
	if base := strings.TrimRight(strings.TrimSpace(publicURL), "/"); base != "" {
		link = base + path
	}
	_, _ = fmt.Fprintln(stdout, link)
	_, _ = fmt.Fprintf(stderr, "Created invite ...%s for roles [%s], expires %s\n", inv.Hint, strings.Join(inv.Roles, ", "), inv.ExpiresAt.UTC().Format("2006-01-02 15:04 UTC"))
	return 0
}
