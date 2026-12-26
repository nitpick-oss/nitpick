package server

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
)

// RoleRule grants roles to the identities it matches, or takes them away. An
// identity holds the roles that its allow rules give it and the hierarchy adds, minus
// the roles any deny rule names. It holds none when no rule matches: a sign-in alone
// grants nothing.
type RoleRule struct {
	Roles []Role

	// Provider is the sign-in provider the rule is for: "password", "oidc", "saml" or
	// "oauth2". A rule must name one, or it would match a user or group on all of them.
	Provider string

	// Exactly one of the following selects who the rule is for.
	User  string // the subject, matched exactly
	Group string // a group the provider reported; * matches a run within one path segment, ** a run across segments, ? one character

	// Deny takes the roles away instead of giving them. A deny rule beats every
	// grant, whichever rule or binding gave the role.
	Deny bool
}

// Validate reports a rule that could never match, or that would match everyone.
func (r RoleRule) Validate() error {
	if len(r.Roles) == 0 {
		return errors.New("a role rule names no role")
	}
	for _, role := range r.Roles {
		if strings.TrimSpace(string(role)) == "" {
			return errors.New("a role rule names an empty role")
		}
	}
	if strings.TrimSpace(r.Provider) == "" {
		return errors.New("a role rule must name its provider: without one it would match the same user or group on every sign-in provider")
	}
	selectors := 0
	for _, s := range []string{r.User, r.Group} {
		if s != "" {
			selectors++
		}
	}
	if selectors != 1 {
		return fmt.Errorf("a role rule must select by exactly one of user or group, got %d", selectors)
	}
	// A group made only of wildcards is every group, which is a grant to everyone who
	// has one. The wildcard belongs inside a name, such as eng-*.
	if r.Group != "" && strings.Trim(r.Group, "*?") == "" {
		return errors.New("a role rule's group is only wildcards, which matches every group; give it a literal part such as eng-*")
	}
	// On a provider where anyone can create a group or an organisation, a wildcard
	// matches names that a stranger can register: acme* matches acme-evil. Name the
	// groups exactly.
	if r.Provider == "oauth2" && strings.ContainsAny(r.Group, "*?") {
		return errors.New("a role rule for the oauth2 provider must name its group exactly: organisation and group names there can be created by anyone, so a wildcard would match a name a stranger registers")
	}
	return nil
}

// RoleMap turns an identity into the roles it holds.
type RoleMap struct {
	rules []RoleRule
	// includes maps a role to the roles holding it also confers.
	includes map[Role][]Role
}

// NewRoleMap checks the rules and returns the map.
func NewRoleMap(rules []RoleRule) (*RoleMap, error) {
	for i, r := range rules {
		if err := r.Validate(); err != nil {
			return nil, fmt.Errorf("role rule %d: %w", i+1, err)
		}
	}
	return &RoleMap{rules: rules}, nil
}

// WithHierarchy returns the map with a role hierarchy: a role maps to the roles that
// holding it also confers. A cycle is refused, since it would make the roles in it
// the same role under different names.
func (m *RoleMap) WithHierarchy(includes map[Role][]Role) (*RoleMap, error) {
	for role, subs := range includes {
		if strings.TrimSpace(string(role)) == "" {
			return nil, errors.New("the role hierarchy names an empty role")
		}
		for _, sub := range subs {
			if strings.TrimSpace(string(sub)) == "" {
				return nil, fmt.Errorf("the role hierarchy gives %q an empty role", role)
			}
		}
	}
	if cycle := hierarchyCycle(includes); cycle != "" {
		return nil, fmt.Errorf("the role hierarchy has a cycle: %s", cycle)
	}
	cp := make(map[Role][]Role, len(includes))
	for role, subs := range includes {
		cp[role] = append([]Role(nil), subs...)
	}
	return &RoleMap{rules: m.rules, includes: cp}, nil
}

// hierarchyCycle names a cycle in the hierarchy, or returns "".
func hierarchyCycle(includes map[Role][]Role) string {
	const (
		unseen = iota
		onPath
		done
	)
	state := map[Role]int{}
	var path []Role
	var visit func(Role) string
	visit = func(r Role) string {
		switch state[r] {
		case done:
			return ""
		case onPath:
			start := 0
			for i, p := range path {
				if p == r {
					start = i
					break
				}
			}
			names := []string{}
			for _, p := range append(append([]Role(nil), path[start:]...), r) {
				names = append(names, string(p))
			}
			return strings.Join(names, " -> ")
		}
		state[r] = onPath
		path = append(path, r)
		subs := append([]Role(nil), includes[r]...)
		sort.Slice(subs, func(i, j int) bool { return subs[i] < subs[j] })
		for _, sub := range subs {
			if c := visit(sub); c != "" {
				return c
			}
		}
		path = path[:len(path)-1]
		state[r] = done
		return ""
	}
	roles := make([]Role, 0, len(includes))
	for r := range includes {
		roles = append(roles, r)
	}
	sort.Slice(roles, func(i, j int) bool { return roles[i] < roles[j] })
	for _, r := range roles {
		if c := visit(r); c != "" {
			return c
		}
	}
	return ""
}

// NamesUser reports whether a rule selects user by name on provider, whatever it grants or
// denies. Case is ignored: local accounts are, so one letter's case must not make a name
// that has rules look free.
func (m *RoleMap) NamesUser(provider, user string) bool {
	if m == nil {
		return false
	}
	return slices.ContainsFunc(m.rules, func(r RoleRule) bool {
		return r.User != "" && r.Provider == provider && strings.EqualFold(r.User, user)
	})
}

// Grant returns the identity with the roles the rules give it.
func (m *RoleMap) Grant(id Identity) Identity { return m.GrantWith(id, nil) }

// GrantWith is Grant with more rules than the map holds, such as bindings kept in the
// database. The map's own rules were checked when it was built. Each extra grant is
// checked here and skipped if it fails, so a row written around the API cannot grant
// what the checks exist to refuse. An extra deny is applied whether or not it passes:
// what makes one invalid, such as a group of only wildcards, makes it match more people
// and never fewer, so skipping it could let through a role someone meant to take away.
func (m *RoleMap) GrantWith(id Identity, extra []RoleRule) Identity {
	granted := map[Role]bool{}
	denied := map[Role]bool{}
	apply := func(rules []RoleRule, checked bool) {
		for _, r := range rules {
			if !checked && !r.Deny && r.Validate() != nil {
				continue
			}
			if r.Provider != id.Provider || !matches(r, id) {
				continue
			}
			for _, role := range r.Roles {
				if r.Deny {
					denied[role] = true
				} else {
					granted[role] = true
				}
			}
		}
	}
	apply(m.rules, true)
	apply(extra, false)

	// The hierarchy adds the roles a granted role confers, however deep. A deny rule
	// takes away the role it names and the roles that role confers, since a person
	// refused owner is refused what owner includes.
	m.expand(granted)
	m.expand(denied)

	id.Roles = nil
	for role := range granted {
		if !denied[role] {
			id.Roles = append(id.Roles, role)
		}
	}
	sort.Slice(id.Roles, func(i, j int) bool { return id.Roles[i] < id.Roles[j] })
	return id
}

// Confers reports whether holding role also gives target, directly or through the
// hierarchy. A role confers itself.
func (m *RoleMap) Confers(role, target Role) bool {
	set := map[Role]bool{role: true}
	m.expand(set)
	return set[target]
}

// expand adds to set every role that a role in it confers, to any depth.
func (m *RoleMap) expand(set map[Role]bool) {
	queue := make([]Role, 0, len(set))
	for role := range set {
		queue = append(queue, role)
	}
	for len(queue) > 0 {
		role := queue[0]
		queue = queue[1:]
		for _, sub := range m.includes[role] {
			if !set[sub] {
				set[sub] = true
				queue = append(queue, sub)
			}
		}
	}
}

func matches(r RoleRule, id Identity) bool {
	if r.User != "" && r.User == id.Subject {
		return true
	}
	if r.Group != "" {
		for _, g := range id.Groups {
			if globMatch(r.Group, g) {
				return true
			}
		}
	}
	return false
}

// globMatch reports whether s matches pattern. * is any run of characters within one
// path segment, so it stops at "/". ** is any run of characters, "/" included. ? is
// any one character other than "/". A pattern with none of them is an exact
// comparison. Stopping * at "/" keeps acme/* from reaching acme/team/sub/anything.
func globMatch(pattern, s string) bool {
	p, t := []rune(pattern), []rune(s)
	// memo[pi][ti] is 1 when matching p[pi:] against t[ti:] failed, so the search is
	// bounded by the two lengths however many wildcards there are.
	memo := make([][]uint8, len(p)+1)
	for i := range memo {
		memo[i] = make([]uint8, len(t)+1)
	}
	var match func(pi, ti int) bool
	match = func(pi, ti int) bool {
		if memo[pi][ti] == 1 {
			return false
		}
		ok := func() bool {
			if pi == len(p) {
				return ti == len(t)
			}
			switch {
			case p[pi] == '*' && pi+1 < len(p) && p[pi+1] == '*':
				next := pi + 2
				for next < len(p) && p[next] == '*' {
					next++
				}
				for k := ti; k <= len(t); k++ {
					if match(next, k) {
						return true
					}
				}
				return false
			case p[pi] == '*':
				for k := ti; k <= len(t); k++ {
					if match(pi+1, k) {
						return true
					}
					if k < len(t) && t[k] == '/' {
						break
					}
				}
				return false
			case p[pi] == '?':
				return ti < len(t) && t[ti] != '/' && match(pi+1, ti+1)
			default:
				return ti < len(t) && p[pi] == t[ti] && match(pi+1, ti+1)
			}
		}()
		if !ok {
			memo[pi][ti] = 1
		}
		return ok
	}
	return match(0, 0)
}

// Rules are the rules the map was built from.
func (m *RoleMap) Rules() []RoleRule { return append([]RoleRule(nil), m.rules...) }

// Check refuses a rule or a hierarchy that names a role not in the declared set, and
// names the set. With nothing declared there is nothing to check against.
func (m *RoleMap) Check(declared []Role) error {
	if len(declared) == 0 {
		return nil
	}
	known := map[Role]bool{}
	var names []string
	for _, r := range declared {
		if !known[r] {
			known[r] = true
			names = append(names, string(r))
		}
	}
	sort.Strings(names)
	for i, rule := range m.rules {
		for _, role := range rule.Roles {
			if !known[role] {
				return fmt.Errorf("role rule %d: no component knows the role %q; the roles are %s", i+1, role, strings.Join(names, ", "))
			}
		}
	}
	for role, subs := range m.includes {
		for _, r := range append([]Role{role}, subs...) {
			if !known[r] {
				return fmt.Errorf("the role hierarchy names %q, which no component knows; the roles are %s", r, strings.Join(names, ", "))
			}
		}
	}
	return nil
}
