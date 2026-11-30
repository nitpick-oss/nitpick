// Package settings keeps the server's configuration in its database, and says
// which value of each setting is in force when a configuration file sets some of
// them as well.
//
// The file wins, key by key. A key the file names cannot be changed from the
// database, and says so; a key it does not name is the database's to change. A
// deployment that must hold a setting fixed puts it in the file, and one that
// wants to change settings at run time leaves them out.
//
// A secret is never stored. A setting that holds one holds a reference to where
// it lives, a file or an environment variable, so a dump of the database holds
// nothing that signs in as the server.
package settings

import (
	"errors"
	"fmt"
	"os"
	"path"
	"regexp"
	"strings"
)

// SecretRef points at a secret without holding it: a file, or an environment
// variable. The file form is the default, since a file is read again each time
// and so follows a rotation, where a variable changes only on restart.
type SecretRef struct {
	file string
	env  string
}

var envName = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)

// errNotReference is what every refusal says. It carries nothing from the input:
// a person may have pasted the secret itself into the field, and the message goes
// to a log and a web page.
var errNotReference = errors.New("a secret is given as a reference, file:/absolute/path or env:NAME, never as the secret itself")

// ParseSecretRef reads "file:/absolute/path" or "env:NAME". Anything else is
// refused, including a bare string that may be the secret.
func ParseSecretRef(s string) (SecretRef, error) {
	switch {
	case strings.HasPrefix(s, "file:"):
		p := strings.TrimPrefix(s, "file:")
		if !path.IsAbs(p) || path.Clean(p) != p {
			return SecretRef{}, errNotReference
		}
		return SecretRef{file: p}, nil
	case strings.HasPrefix(s, "env:"):
		n := strings.TrimPrefix(s, "env:")
		if !envName.MatchString(n) {
			return SecretRef{}, errNotReference
		}
		return SecretRef{env: n}, nil
	}
	return SecretRef{}, errNotReference
}

// String is the reference as it is written, which is safe to show and to log.
func (r SecretRef) String() string {
	if r.env != "" {
		return "env:" + r.env
	}
	return "file:" + r.file
}

// Read returns the secret now, with surrounding whitespace removed. It is read
// each time and never kept, so a rotated file takes effect on the next call. An
// absent or empty secret is an error: an empty client secret sent to an identity
// provider would look like one that is set.
func (r SecretRef) Read() (secret string, err error) {
	if r.env != "" {
		v, ok := os.LookupEnv(r.env)
		secret = strings.TrimSpace(v)
		if !ok || secret == "" {
			return "", fmt.Errorf("the environment variable %s is not set or is empty", r.env)
		}
		return secret, nil
	}
	b, err := os.ReadFile(r.file)
	if err != nil {
		return "", fmt.Errorf("read the secret at %s: %w", r.file, err)
	}
	secret = strings.TrimSpace(string(b))
	if secret == "" {
		return "", fmt.Errorf("the secret file %s is empty", r.file)
	}
	return secret, nil
}
