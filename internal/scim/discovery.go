package scim

import (
	"net/http"
	"strings"
)

type attr struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	MultiValued bool   `json:"multiValued"`
	Description string `json:"description"`
	Required    bool   `json:"required"`
	CaseExact   bool   `json:"caseExact"`
	Mutability  string `json:"mutability"`
	Returned    string `json:"returned"`
	Uniqueness  string `json:"uniqueness"`
}

func a(name, typ, desc string, required bool, uniq string) attr {
	return attr{Name: name, Type: typ, Description: desc, Required: required, Mutability: "readWrite", Returned: "default", Uniqueness: uniq}
}

func (c *Component) schemaDocs() map[string]map[string]any {
	meta := func(id string) map[string]any {
		return map[string]any{"resourceType": "Schema", "location": c.store.location("Schemas", id)}
	}
	return map[string]map[string]any{
		SchemaUser: {
			"schemas": []string{SchemaSchema}, "id": SchemaUser, "name": "User", "description": "A person who may sign in.",
			"attributes": []attr{
				a("userName", "string", "The name the person signs in by.", true, "server"),
				a("externalId", "string", "The identifier the provisioning client uses.", false, "server"),
				a("displayName", "string", "The name to show.", false, "none"),
				a("name", "complex", "The person's name (givenName and familyName are kept).", false, "none"),
				{Name: "emails", Type: "complex", MultiValued: true, Description: "Email addresses, at most ten.", Mutability: "readWrite", Returned: "default", Uniqueness: "none"},
				a("active", "boolean", "Whether the person may sign in. Switching it off ends their sessions.", false, "none"),
				{Name: "groups", Type: "complex", MultiValued: true, Description: "The groups the person is in.", Mutability: "readOnly", Returned: "default", Uniqueness: "none"},
			},
			"meta": meta(SchemaUser),
		},
		SchemaGroup: {
			"schemas": []string{SchemaSchema}, "id": SchemaGroup, "name": "Group", "description": "A set of people. A group's name is what a role rule selects on.",
			"attributes": []attr{
				a("displayName", "string", "The name of the group.", true, "server"),
				a("externalId", "string", "The identifier the provisioning client uses.", false, "server"),
				{Name: "members", Type: "complex", MultiValued: true, Description: "The users in the group.", Mutability: "readWrite", Returned: "default", Uniqueness: "none"},
			},
			"meta": meta(SchemaGroup),
		},
	}
}

func (c *Component) serviceProviderConfig(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"schemas":        []string{SchemaSPC},
		"patch":          map[string]any{"supported": true},
		"bulk":           map[string]any{"supported": false, "maxOperations": 0, "maxPayloadSize": 0},
		"filter":         map[string]any{"supported": true, "maxResults": maxCount},
		"changePassword": map[string]any{"supported": false},
		"sort":           map[string]any{"supported": false},
		"etag":           map[string]any{"supported": false},
		"authenticationSchemes": []map[string]any{{
			"type": "oauthbearertoken", "name": "Bearer token", "primary": true,
			"description": "A long random secret in the Authorization header: Authorization: Bearer <token>.",
		}},
		"meta": map[string]any{"resourceType": "ServiceProviderConfig", "location": c.store.location("ServiceProviderConfig", "")},
	})
}

func (c *Component) resourceTypeDocs() []map[string]any {
	doc := func(id, endpoint, schema string) map[string]any {
		return map[string]any{
			"schemas": []string{SchemaRType}, "id": id, "name": id, "endpoint": endpoint, "schema": schema,
			"meta": map[string]any{"resourceType": "ResourceType", "location": c.store.location("ResourceTypes", id)},
		}
	}
	return []map[string]any{doc("User", "/Users", SchemaUser), doc("Group", "/Groups", SchemaGroup)}
}

func (c *Component) resourceTypes(w http.ResponseWriter, _ *http.Request) {
	docs := c.resourceTypeDocs()
	writeJSON(w, http.StatusOK, listResponse(len(docs), page{start: 1}, docs, len(docs)))
}

func (c *Component) resourceType(w http.ResponseWriter, r *http.Request) {
	for _, d := range c.resourceTypeDocs() {
		if strings.EqualFold(d["id"].(string), r.PathValue("id")) {
			writeJSON(w, http.StatusOK, d)
			return
		}
	}
	writeError(w, http.StatusNotFound, "", "no such resource type")
}

func (c *Component) schemas(w http.ResponseWriter, _ *http.Request) {
	docs := c.schemaDocs()
	list := []map[string]any{docs[SchemaUser], docs[SchemaGroup]}
	writeJSON(w, http.StatusOK, listResponse(len(list), page{start: 1}, list, len(list)))
}

func (c *Component) schema(w http.ResponseWriter, r *http.Request) {
	if d, ok := c.schemaDocs()[r.PathValue("id")]; ok {
		writeJSON(w, http.StatusOK, d)
		return
	}
	writeError(w, http.StatusNotFound, "", "no such schema")
}
