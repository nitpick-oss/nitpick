package main

import "testing"

func TestADenyRuleDoesNotCountAsGrantingTheRole(t *testing.T) {
	var c fileConfig
	c.Roles = append(c.Roles, struct {
		Role     string `yaml:"role"`
		Provider string `yaml:"provider"`
		User     string `yaml:"user"`
		Group    string `yaml:"group"`
		Deny     bool   `yaml:"deny"`
	}{Role: "admin", User: "ana", Deny: true})
	if c.grantsRole("admin") {
		t.Fatal("a file that only denies admin was taken to grant it")
	}
	c.Roles = append(c.Roles, c.Roles[0])
	c.Roles[1].Deny = false
	if !c.grantsRole("admin") {
		t.Error("an allow rule for admin was not counted beside a deny")
	}
}
