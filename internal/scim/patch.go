package scim

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"gorm.io/gorm"
)

// patchOp is one operation of a PATCH request (RFC 7644 section 3.5.2).
type patchOp struct {
	Op    string          `json:"op"`
	Path  string          `json:"path"`
	Value json.RawMessage `json:"value"`
}

type patchRequest struct {
	Schemas    []string  `json:"schemas"`
	Operations []patchOp `json:"Operations"`
}

// normPath lower-cases a path and drops the schema prefix of the core User or Group
// schema. A path in another schema, such as the enterprise extension, names an
// attribute this server does not keep, and is returned whole so it is ignored.
func normPath(p string) string {
	p = strings.TrimSpace(p)
	for _, prefix := range []string{SchemaUser + ":", SchemaGroup + ":"} {
		if len(p) > len(prefix) && strings.EqualFold(p[:len(prefix)], prefix) {
			p = p[len(prefix):]
		}
	}
	return strings.ToLower(p)
}

func opKind(op string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(op)) {
	case "add":
		return "add", nil
	case "replace":
		return "replace", nil
	case "remove":
		return "remove", nil
	}
	return "", invalid("%q is not an operation: use add, replace or remove", op)
}

func checkOps(ops []patchOp) error {
	if len(ops) == 0 {
		return invalid("a PATCH needs at least one operation")
	}
	if len(ops) > maxPatchOps {
		return invalid("a PATCH holds at most %d operations", maxPatchOps)
	}
	return nil
}

func asString(raw json.RawMessage) (string, error) {
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", invalid("the value is not a string")
	}
	return s, nil
}

func asBool(raw json.RawMessage) (bool, error) {
	b, err := parseBool(raw)
	if err != nil || b == nil {
		return false, invalid("active must be true or false")
	}
	return *b, nil
}

// patchUser applies ops to a user row. An attribute the server does not keep is
// ignored, since providers send many; one it keeps and cannot take is an error.
func patchUser(r *userRow, ops []patchOp) error {
	if err := checkOps(ops); err != nil {
		return err
	}
	for _, o := range ops {
		kind, err := opKind(o.Op)
		if err != nil {
			return err
		}
		path := normPath(o.Path)
		if path == "" {
			if err := userFromObject(r, o.Value, kind); err != nil {
				return err
			}
			continue
		}
		if err := userSet(r, path, o.Value, kind); err != nil {
			return err
		}
	}
	return nil
}

// userFromObject handles an operation with no path, whose value is an object of
// attributes, as Okta sends.
func userFromObject(r *userRow, raw json.RawMessage, kind string) error {
	if kind == "remove" {
		return invalid("remove needs a path")
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return invalid("an operation with no path needs an object as its value")
	}
	for k, v := range obj {
		if err := userSet(r, normPath(k), v, kind); err != nil {
			return err
		}
	}
	return nil
}

var emailPath = regexp.MustCompile(`^emails(\[[^\]]*\])?(\.value)?$`)

func userSet(r *userRow, path string, raw json.RawMessage, kind string) error {
	clear := kind == "remove"
	switch {
	case path == "active":
		if clear {
			return invalid("active cannot be removed")
		}
		b, err := asBool(raw)
		if err != nil {
			return err
		}
		r.Active = b
	case path == "username":
		if clear {
			return invalid("userName cannot be removed")
		}
		s, err := asString(raw)
		if err != nil {
			return err
		}
		if err := validateUser(userInput{UserName: s}, true); err != nil {
			return invalid("%v", err)
		}
		r.UserName, r.UserKey = strings.TrimSpace(s), userKey(s)
	case path == "externalid":
		if clear {
			r.ExternalID = nil
			return nil
		}
		s, err := asString(raw)
		if err != nil {
			return err
		}
		if err := validateUser(userInput{UserName: "x", ExternalID: &s}, true); err != nil {
			return invalid("%v", err)
		}
		r.ExternalID = nonEmpty(&s)
	case path == "displayname":
		return setText(&r.DisplayName, raw, clear)
	case path == "name":
		if clear {
			r.GivenName, r.FamilyName = "", ""
			return nil
		}
		var n Name
		if err := json.Unmarshal(raw, &n); err != nil {
			return invalid("name must be an object")
		}
		r.GivenName, r.FamilyName = n.GivenName, n.FamilyName
		return validateText(r.GivenName, r.FamilyName)
	case path == "name.givenname":
		return setText(&r.GivenName, raw, clear)
	case path == "name.familyname":
		return setText(&r.FamilyName, raw, clear)
	case emailPath.MatchString(path):
		return setEmails(r, raw, clear)
	}
	// Anything else is an attribute this server does not keep.
	return nil
}

func validateText(vs ...string) error {
	for _, v := range vs {
		if len(v) > maxStringLen || hasControl(v) {
			return invalid("a name is longer than %d bytes or holds a control character", maxStringLen)
		}
	}
	return nil
}

func setText(dst *string, raw json.RawMessage, clear bool) error {
	if clear {
		*dst = ""
		return nil
	}
	s, err := asString(raw)
	if err != nil {
		return err
	}
	if err := validateText(s); err != nil {
		return err
	}
	*dst = s
	return nil
}

// setEmails takes either a list of emails or one address, which is what a path such as
// emails[type eq "work"].value carries.
func setEmails(r *userRow, raw json.RawMessage, clear bool) error {
	if clear {
		r.Emails, r.EmailKey = "", ""
		return nil
	}
	var list []Email
	if err := json.Unmarshal(raw, &list); err != nil {
		s, serr := asString(raw)
		if serr != nil {
			return invalid("emails must be a list or an address")
		}
		list = []Email{{Value: s, Type: "work", Primary: true}}
	}
	if len(list) > maxEmails {
		return invalid("at most %d emails", maxEmails)
	}
	for _, e := range list {
		if len(e.Value) > maxEmailLen || hasControl(e.Value) {
			return invalid("an email is longer than %d bytes or holds a control character", maxEmailLen)
		}
	}
	r.Emails, r.EmailKey = marshalEmails(list)
	return nil
}

var memberPath = regexp.MustCompile(`^members(\[value eq "([^"]*)"\])?$`)

var errInvalidMemberPath = errors.New("unsupported group member path")

// patchGroup applies ops to a group row and its memberships.
func patchGroup(tx *gorm.DB, r *groupRow, ops []patchOp) error {
	if err := checkOps(ops); err != nil {
		return err
	}
	for _, o := range ops {
		kind, err := opKind(o.Op)
		if err != nil {
			return err
		}
		path := normPath(o.Path)
		if path != "" {
			if err := groupSet(tx, r, path, o.Value, kind); err != nil {
				return err
			}
			continue
		}
		if kind == "remove" {
			return invalid("remove needs a path")
		}
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(o.Value, &obj); err != nil {
			return invalid("an operation with no path needs an object as its value")
		}
		for k, v := range obj {
			if err := groupSet(tx, r, normPath(k), v, kind); err != nil {
				return err
			}
		}
	}
	return nil
}

func groupSet(tx *gorm.DB, r *groupRow, path string, raw json.RawMessage, kind string) error {
	switch {
	case path == "displayname":
		if kind == "remove" {
			return invalid("displayName cannot be removed")
		}
		s, err := asString(raw)
		if err != nil {
			return err
		}
		if err := validateGroup(groupInput{DisplayName: s}, true); err != nil {
			return invalid("%v", err)
		}
		r.DisplayName = strings.TrimSpace(s)
	case path == "externalid":
		if kind == "remove" {
			r.ExternalID = nil
			return nil
		}
		s, err := asString(raw)
		if err != nil {
			return err
		}
		if err := validateGroup(groupInput{DisplayName: "x", ExternalID: &s}, true); err != nil {
			return invalid("%v", err)
		}
		r.ExternalID = nonEmpty(&s)
	case strings.HasPrefix(path, "members"):
		m := memberPath.FindStringSubmatch(path)
		if m == nil || (m[1] != "" && (kind != "remove" || strings.TrimSpace(m[2]) == "")) {
			return errInvalidMemberPath
		}
		return patchMembers(tx, r.ID, m[2], raw, kind)
	}
	return nil
}

func memberIDs(raw json.RawMessage) ([]string, error) {
	var refs []Ref
	if err := json.Unmarshal(raw, &refs); err != nil {
		return nil, invalid("members must be a list of {\"value\": id}")
	}
	ids := make([]string, 0, len(refs))
	for _, m := range refs {
		if m.Value == "" {
			return nil, invalid("a member has no value")
		}
		ids = append(ids, m.Value)
	}
	return ids, nil
}

func patchMembers(tx *gorm.DB, groupID, filterID string, raw json.RawMessage, kind string) error {
	var current []string
	if err := tx.Model(&memberRow{}).Where("group_id = ?", groupID).Pluck("user_id", &current).Error; err != nil {
		return err
	}
	set := map[string]bool{}
	for _, id := range current {
		set[id] = true
	}
	switch kind {
	case "replace":
		ids, err := memberIDs(raw)
		if err != nil {
			return err
		}
		return setMembers(tx, groupID, ids)
	case "add":
		ids, err := memberIDs(raw)
		if err != nil {
			return err
		}
		for _, id := range ids {
			if !set[id] {
				set[id] = true
				current = append(current, id)
			}
		}
		return setMembers(tx, groupID, current)
	case "remove":
		var drop []string
		switch {
		case filterID != "":
			drop = []string{filterID}
		case len(raw) > 0 && string(raw) != "null":
			ids, err := memberIDs(raw)
			if err != nil {
				return err
			}
			drop = ids
		default:
			// remove "members" with no filter and no value removes them all.
			return setMembers(tx, groupID, nil)
		}
		gone := map[string]bool{}
		for _, id := range drop {
			gone[id] = true
		}
		var keep []string
		for _, id := range current {
			if !gone[id] {
				keep = append(keep, id)
			}
		}
		return setMembers(tx, groupID, keep)
	}
	return fmt.Errorf("unreachable operation %q", kind)
}
