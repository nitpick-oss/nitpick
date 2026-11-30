package settings

import (
	"errors"
	"fmt"
	"strings"
)

// Policy bounds where a secret reference stored in the database may point. Whoever
// writes a setting also names the issuer the server sends what it reads to, so an
// unbounded reference would read the users file, the SAML key or a service account
// token. A reference in the configuration file is the operator's and is not bounded.
// The zero Policy permits nothing.
type Policy struct {
	// SecretDir is the directory database references may point inside. Empty
	// permits no file reference.
	SecretDir string
	// SecretEnvPrefix is what the name of a database environment reference must
	// start with, and must go beyond. Empty permits no environment reference.
	SecretEnvPrefix string
}

// DefaultPolicy is the directory the chart mounts secrets at, and the prefix the
// documentation tells an operator to give them. The directory is not under
// /etc/nitpick, where the configuration Secret is mounted read-only: a mount point
// cannot be made inside a read-only Secret volume.
func DefaultPolicy() Policy {
	return Policy{SecretDir: "/etc/nitpick-secrets", SecretEnvPrefix: "NITPICK_SECRET_"}
}

var errNotPermitted = errors.New("a secret reference set in the database must name a file inside the secrets directory or a variable with the secrets prefix")

// Permits reports whether a reference stored in the database may be followed. The
// reference was parsed, so a file path is absolute and has no dot segments: a
// prefix match on the directory with its separator cannot be walked out of.
func (p Policy) Permits(r SecretRef) error {
	if r.env != "" {
		if p.SecretEnvPrefix == "" || !strings.HasPrefix(r.env, p.SecretEnvPrefix) || r.env == p.SecretEnvPrefix {
			return fmt.Errorf("%w (prefix %q)", errNotPermitted, p.SecretEnvPrefix)
		}
		return nil
	}
	if p.SecretDir == "" || !strings.HasPrefix(r.file, strings.TrimSuffix(p.SecretDir, "/")+"/") {
		return fmt.Errorf("%w (directory %q)", errNotPermitted, p.SecretDir)
	}
	return nil
}

// checkStored is Check plus what only a database value must satisfy.
func (p Policy) checkStored(s Spec, raw []byte) error {
	if err := s.Check(raw); err != nil {
		return err
	}
	if s.Kind != KindSecretRef {
		return nil
	}
	// Check parsed it, so this cannot fail on shape.
	v, _ := text(raw)
	ref, _ := ParseSecretRef(v)
	if err := p.Permits(ref); err != nil {
		return fmt.Errorf("setting %s: %w", s.Key, err)
	}
	return nil
}
