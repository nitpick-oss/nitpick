package server

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"
)

// DirectoryEntry is what a directory, such as a SCIM provisioning feed, knows about
// one person.
type DirectoryEntry struct {
	// Governed is true when the directory is the authority for the person's provider.
	// For a governed provider only people the directory lists may sign in. For any
	// other provider the rest of the entry is ignored.
	Governed bool

	// Known is true when the directory lists the person, and Active when it has not
	// switched them off.
	Known  bool
	Active bool

	// Provisional is true for a person the directory does not list but lets in, because it
	// is set to accept the provider's word for who may sign in. They are governed in one
	// way: with ReplaceGroups, the groups the provider reports for them are ignored too.
	Provisional bool

	// Groups are the groups the directory puts the person in.
	Groups []string

	// ReplaceGroups makes Groups the person's only groups. A group name the sign-in
	// provider reports is then ignored, since a name there can be one a stranger
	// registered. Without it the two lists are joined.
	ReplaceGroups bool

	// Generation counts the times the directory has revoked the person's sessions. A
	// session records the generation it began under, and is void once the directory's
	// is higher. It is a counter and not a time, so servers whose clocks differ agree
	// on which sessions a revocation ended.
	Generation uint64

	// LocalAccount is true when the entry is a password account in this server's own
	// database. See Identity.LocalAccount.
	LocalAccount bool
}

// Allows reports whether the entry leaves the person free to use the server. An entry no
// directory governs does.
func (e DirectoryEntry) Allows() bool {
	return !e.Governed || ((e.Known || e.Provisional) && e.Active)
}

// Directory answers for the people a provisioning feed manages.
type Directory interface {
	Lookup(ctx context.Context, provider, subject string) (DirectoryEntry, error)
}

// CombineDirectories composes multiple directories so each can govern its own
// sign-in provider (for example database password accounts alongside SCIM).
// Lookup returns the first entry with Governed true.
func CombineDirectories(dirs ...Directory) Directory {
	var active []Directory
	for _, d := range dirs {
		if d != nil {
			active = append(active, d)
		}
	}
	switch len(active) {
	case 0:
		return nil
	case 1:
		return active[0]
	default:
		return multiDirectory(active)
	}
}

type multiDirectory []Directory

func (m multiDirectory) Lookup(ctx context.Context, provider, subject string) (DirectoryEntry, error) {
	for _, d := range m {
		entry, err := d.Lookup(ctx, provider, subject)
		if err != nil {
			return DirectoryEntry{}, err
		}
		if entry.Governed {
			return entry, nil
		}
	}
	return DirectoryEntry{}, nil
}

// RuleSource supplies role rules kept outside the configuration file, such as
// bindings an administrator manages at run time. They are read on every request, so a
// change applies at once.
type RuleSource interface {
	Rules(ctx context.Context) ([]RoleRule, error)
}

// AuditEvent is one entry of the audit trail.
type AuditEvent struct {
	At time.Time
	// Actor is who did it: "provider:subject" for a person, "token:name" for a
	// machine, "" for the server itself.
	Actor string
	// Action is a short verb phrase, such as "sign_in" or "binding.create".
	Action string
	// Target is what it was done to.
	Target string
	// Outcome is "ok", "denied" or "error".
	Outcome string
	// Detail is one line of context. It never holds a secret.
	Detail string
}

// Auditor keeps the audit trail. Record must not block the request that caused the
// event for long, and a failure to record must not become a failure to serve.
type Auditor interface {
	Record(ctx context.Context, e AuditEvent)
}

// Denial says why an identity was refused.
type Denial string

const (
	denyNone          Denial = ""
	denyDeactivated   Denial = "the account is deactivated"
	denyNotProvision  Denial = "the account was not provisioned"
	denySessionRevoke Denial = "the session was ended by a revocation"
)

// ErrAccessDenied is returned for a person the directory refuses.
var ErrAccessDenied = errors.New("access denied")

// access decides what an identity may do, from the rules, the bindings and the
// directory. It is consulted at sign-in and on every request that carries a session,
// so a change to any of them applies at once and not at the next sign-in.
type access struct {
	roles     *RoleMap
	rules     RuleSource
	directory Directory
}

// resolution is what the server concludes about an identity.
type resolution struct {
	// Identity holds the roles it has now.
	Identity Identity
	// Denial is set when the identity must not be served.
	Denial Denial
	// Generation is the directory's revocation count for the person, for a session that
	// is starting to record.
	Generation uint64
}

// resolve works out the roles an identity holds now. For a session already open, the
// identity carries the generation it began under; for a sign-in, signIn is true and the
// generation it will carry is returned. An error means the answer could not be read,
// and the caller must treat it as a denial.
func (a *access) resolve(ctx context.Context, id Identity, signIn bool) (resolution, error) {
	id.LocalAccount = false
	res := resolution{Identity: id}
	if a.directory != nil {
		entry, err := a.directory.Lookup(ctx, id.Provider, id.directoryName())
		if err != nil {
			return res, err
		}
		if entry.Governed {
			res.Generation = entry.Generation
			switch {
			case !entry.Known && !entry.Provisional:
				res.Denial = denyNotProvision
				return res, nil
			case !entry.Active:
				res.Denial = denyDeactivated
				return res, nil
			case !signIn && id.DirectoryGen < entry.Generation,
				signIn && id.VerifiedGen != nil && *id.VerifiedGen < entry.Generation:
				res.Denial = denySessionRevoke
				return res, nil
			}
			id.LocalAccount = entry.LocalAccount
			if entry.ReplaceGroups {
				id.Groups = entry.Groups
			} else {
				id.Groups = unionStrings(id.Groups, entry.Groups)
			}
		}
	}
	var extra []RoleRule
	if a.rules != nil {
		var err error
		if extra, err = a.rules.Rules(ctx); err != nil {
			return res, err
		}
	}
	res.Identity = a.roles.GrantWith(id, extra)
	return res, nil
}

func unionStrings(a, b []string) []string {
	if len(b) == 0 {
		return a
	}
	seen := make(map[string]bool, len(a)+len(b))
	out := make([]string, 0, len(a)+len(b))
	for _, list := range [][]string{a, b} {
		for _, s := range list {
			if !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		}
	}
	return out
}

// actorOf names a person for the audit trail.
func actorOf(id Identity) string { return id.Provider + ":" + id.Subject }

// record writes to the audit trail when there is one.
func (s *Server) record(ctx context.Context, e AuditEvent) {
	if s.audit == nil {
		return
	}
	if e.At.IsZero() {
		e.At = time.Now().UTC()
	}
	s.audit.Record(ctx, e)
}

// recordThrottled records an event at most once in every interval for a key, and says
// in the next entry how many it left out. A failing database or a stream of bad
// passwords then cannot fill the audit trail with one line a request.
func (s *Server) recordThrottled(ctx context.Context, key string, every time.Duration, e AuditEvent) {
	s.throttleMu.Lock()
	if s.throttle == nil {
		s.throttle = map[string]*throttled{}
	}
	t := s.throttle[key]
	if t == nil {
		t = &throttled{}
		s.throttle[key] = t
	}
	if time.Since(t.last) < every {
		t.skipped++
		s.throttleMu.Unlock()
		return
	}
	skipped := t.skipped
	t.last, t.skipped = time.Now(), 0
	s.throttleMu.Unlock()
	if skipped > 0 {
		e.Detail = strings.TrimSpace(e.Detail + " (" + strconv.Itoa(skipped) + " more since the last entry)")
	}
	s.record(ctx, e)
}

type throttled struct {
	last    time.Time
	skipped int
}

// auditFault records that the access check could not run.
func (s *Server) auditFault(ctx context.Context, action, detail string) {
	s.recordThrottled(ctx, "fault:"+action, time.Minute, AuditEvent{Action: action, Outcome: "error", Detail: detail})
}
