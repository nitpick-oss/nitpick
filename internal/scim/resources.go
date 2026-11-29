// Package scim is a SCIM 2.0 server (RFC 7643 and 7644) for provisioning the people
// and groups of the nitpick server from an identity provider such as Okta, Entra ID
// or Keycloak, and the directory the server asks about them on every request.
package scim

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Schema URNs.
const (
	SchemaUser    = "urn:ietf:params:scim:schemas:core:2.0:User"
	SchemaGroup   = "urn:ietf:params:scim:schemas:core:2.0:Group"
	SchemaError   = "urn:ietf:params:scim:api:messages:2.0:Error"
	SchemaList    = "urn:ietf:params:scim:api:messages:2.0:ListResponse"
	SchemaPatch   = "urn:ietf:params:scim:api:messages:2.0:PatchOp"
	SchemaSPC     = "urn:ietf:params:scim:schemas:core:2.0:ServiceProviderConfig"
	SchemaRType   = "urn:ietf:params:scim:schemas:core:2.0:ResourceType"
	SchemaSchema  = "urn:ietf:params:scim:schemas:core:2.0:Schema"
	ContentType   = "application/scim+json"
	maxStringLen  = 255
	maxEmailLen   = 320
	maxEmails     = 10
	maxMembers    = 10000
	maxPatchOps   = 1000
	maxBody       = 4 << 20
	defaultCount  = 100
	maxCount      = 200
	maxStartIndex = 1_000_000
)

// Meta is the common metadata of a resource.
type Meta struct {
	ResourceType string    `json:"resourceType"`
	Created      time.Time `json:"created"`
	LastModified time.Time `json:"lastModified"`
	Location     string    `json:"location"`
}

// Name is a person's name.
type Name struct {
	Formatted  string `json:"formatted,omitempty"`
	GivenName  string `json:"givenName,omitempty"`
	FamilyName string `json:"familyName,omitempty"`
}

// Email is one address of a person.
type Email struct {
	Value   string `json:"value"`
	Type    string `json:"type,omitempty"`
	Primary bool   `json:"primary,omitempty"`
}

// Ref points at another resource.
type Ref struct {
	Value   string `json:"value"`
	Ref     string `json:"$ref,omitempty"`
	Display string `json:"display,omitempty"`
	Type    string `json:"type,omitempty"`
}

// User is the SCIM User resource, as the server returns it.
type User struct {
	Schemas     []string `json:"schemas"`
	ID          string   `json:"id"`
	ExternalID  string   `json:"externalId,omitempty"`
	UserName    string   `json:"userName"`
	Name        *Name    `json:"name,omitempty"`
	DisplayName string   `json:"displayName,omitempty"`
	Emails      []Email  `json:"emails,omitempty"`
	Active      bool     `json:"active"`
	Groups      []Ref    `json:"groups,omitempty"`
	Meta        Meta     `json:"meta"`
}

// Group is the SCIM Group resource.
type Group struct {
	Schemas     []string `json:"schemas"`
	ID          string   `json:"id"`
	ExternalID  string   `json:"externalId,omitempty"`
	DisplayName string   `json:"displayName"`
	Members     []Ref    `json:"members,omitempty"`
	Meta        Meta     `json:"meta"`
}

// userInput is what a client may set on a user. A nil pointer is a field the client
// did not send, which a PATCH leaves alone and a PUT clears.
type userInput struct {
	UserName    string
	ExternalID  *string
	GivenName   *string
	FamilyName  *string
	DisplayName *string
	Emails      *[]Email
	Active      *bool
}

// groupInput is what a client may set on a group.
type groupInput struct {
	DisplayName string
	ExternalID  *string
	Members     *[]string // user ids
}

// rawUser is the wire form of a user the client sends.
type rawUser struct {
	Schemas     []string        `json:"schemas"`
	UserName    string          `json:"userName"`
	ExternalID  *string         `json:"externalId"`
	Name        *Name           `json:"name"`
	DisplayName *string         `json:"displayName"`
	Emails      *[]Email        `json:"emails"`
	Active      json.RawMessage `json:"active"`
}

type rawGroup struct {
	Schemas     []string `json:"schemas"`
	DisplayName string   `json:"displayName"`
	ExternalID  *string  `json:"externalId"`
	Members     *[]Ref   `json:"members"`
}

// parseBool reads a boolean that some providers send as a string. Entra ID sends
// "True" and "False".
func parseBool(raw json.RawMessage) (*bool, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var b bool
	if err := json.Unmarshal(raw, &b); err == nil {
		return &b, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		switch strings.ToLower(strings.TrimSpace(s)) {
		case "true":
			t := true
			return &t, nil
		case "false":
			f := false
			return &f, nil
		}
	}
	return nil, fmt.Errorf("active must be true or false")
}

func toUserInput(r rawUser) (userInput, error) {
	in := userInput{UserName: r.UserName, ExternalID: r.ExternalID, DisplayName: r.DisplayName, Emails: r.Emails}
	if r.Name != nil {
		g, f := r.Name.GivenName, r.Name.FamilyName
		in.GivenName, in.FamilyName = &g, &f
	}
	active, err := parseBool(r.Active)
	if err != nil {
		return in, err
	}
	in.Active = active
	return in, nil
}

func toGroupInput(r rawGroup) groupInput {
	in := groupInput{DisplayName: r.DisplayName, ExternalID: r.ExternalID}
	if r.Members != nil {
		ids := make([]string, 0, len(*r.Members))
		for _, m := range *r.Members {
			ids = append(ids, m.Value)
		}
		in.Members = &ids
	}
	return in
}

func hasControl(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

// validateUser refuses what the store could not keep or what would be unsafe to show.
func validateUser(in userInput, requireUserName bool) error {
	if requireUserName && strings.TrimSpace(in.UserName) == "" {
		return fmt.Errorf("userName is required")
	}
	check := func(name, v string, max int) error {
		if len(v) > max {
			return fmt.Errorf("%s is longer than %d bytes", name, max)
		}
		if hasControl(v) {
			return fmt.Errorf("%s holds a control character", name)
		}
		return nil
	}
	if err := check("userName", in.UserName, maxStringLen); err != nil {
		return err
	}
	for name, p := range map[string]*string{"externalId": in.ExternalID, "displayName": in.DisplayName, "givenName": in.GivenName, "familyName": in.FamilyName} {
		if p != nil {
			if err := check(name, *p, maxStringLen); err != nil {
				return err
			}
		}
	}
	if in.Emails != nil {
		if len(*in.Emails) > maxEmails {
			return fmt.Errorf("at most %d emails", maxEmails)
		}
		for _, e := range *in.Emails {
			if err := check("an email", e.Value, maxEmailLen); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateGroup(in groupInput, requireName bool) error {
	if requireName && strings.TrimSpace(in.DisplayName) == "" {
		return fmt.Errorf("displayName is required")
	}
	if len(in.DisplayName) > maxStringLen || hasControl(in.DisplayName) {
		return fmt.Errorf("displayName is longer than %d bytes or holds a control character", maxStringLen)
	}
	if in.ExternalID != nil && (len(*in.ExternalID) > maxStringLen || hasControl(*in.ExternalID)) {
		return fmt.Errorf("externalId is longer than %d bytes or holds a control character", maxStringLen)
	}
	if in.Members != nil && len(*in.Members) > maxMembers {
		return fmt.Errorf("a group holds at most %d members", maxMembers)
	}
	return nil
}
