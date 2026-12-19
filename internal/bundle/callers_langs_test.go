package bundle

import (
	"strings"
	"testing"
)

func TestCallersRustAttachesFunctionAndConstantAndIgnoresUnimported(t *testing.T) {
	util := `pub fn parse_limit(raw: &str, max: usize) -> usize {
    raw.parse().unwrap_or(max)
}
`
	handler := `use crate::util::parse_limit;

const MAX_ITEMS: usize = 64;

pub fn handle_list(q: &str) -> usize {
    parse_limit(q, MAX_ITEMS)
}
`
	unrelated := `pub fn handle_other(q: &str) -> usize {
    parse_limit(q, 10)
}
`
	tree := fakeTree{
		"Cargo.toml":       "[package]\nname = \"demo\"\n",
		"src/util.rs":      util,
		"src/handler.rs":   handler,
		"src/unrelated.rs": unrelated,
	}
	plan := assembleCallers(t, tree, true, modifiedFile("src/util.rs", util, 2))
	got := strings.Join(callerNames(plan), "\n")
	if !strings.Contains(got, "src/handler.rs:handle_list calls util::parse_limit") {
		t.Errorf("missing Rust caller in:\n%s", got)
	}
	if !strings.Contains(got, "MAX_ITEMS") {
		t.Errorf("missing Rust caller constant MAX_ITEMS in:\n%s", got)
	}
	if strings.Contains(got, "src/unrelated.rs") {
		t.Errorf("attached Rust caller without crate import:\n%s", got)
	}
}

func TestCallersRustSkipsCfgTestAndUnreferencedMethodReceivers(t *testing.T) {
	store := `pub struct Store;
impl Store {
    pub fn fetch(&self) -> usize {
        42
    }
}
pub fn helper() -> usize { 1 }
`
	wrongType := `use crate::store::helper;

pub fn run(other: Other) -> usize {
    let _ = helper();
    other.fetch()
}

#[cfg(test)]
mod tests {
    use crate::store::Store;
    fn check(s: Store) { let _ = s.fetch(); }
}
`
	tree := fakeTree{
		"Cargo.toml":       "[package]\nname = \"demo\"\n",
		"src/store.rs":     store,
		"src/wrongtype.rs": wrongType,
	}
	plan := assembleCallers(t, tree, true, modifiedFile("src/store.rs", store, 4))
	got := strings.Join(callerNames(plan), "\n")
	if got != "" {
		t.Errorf("unexpected Rust method callers attached for unreferenced receiver or #[cfg(test)]:\n%s", got)
	}
}

func TestCallersJavaAttachesImportedCallerAndConstant(t *testing.T) {
	store := `package com.acme.store;

public class UserStore {
    public String lookup(int id) {
        return "user-" + id;
    }
}
`
	service := `package com.acme.api;

import com.acme.store.UserStore;

public class UserService {
    private static final int DEFAULT_ID = 7;

    public String load(UserStore store) {
        return store.lookup(DEFAULT_ID);
    }
}
`
	unrelated := `package com.acme.other;

public class OtherService {
    public String load(Object o) {
        return o.lookup(1);
    }
}
`
	tree := fakeTree{
		"src/main/java/com/acme/store/UserStore.java":    store,
		"src/main/java/com/acme/api/UserService.java":    service,
		"src/main/java/com/acme/other/OtherService.java": unrelated,
	}
	plan := assembleCallers(t, tree, true, modifiedFile("src/main/java/com/acme/store/UserStore.java", store, 5))
	got := strings.Join(callerNames(plan), "\n")
	if !strings.Contains(got, "UserService.java:load calls UserStore.lookup") {
		t.Errorf("missing Java caller in:\n%s", got)
	}
	if !strings.Contains(got, "DEFAULT_ID") {
		t.Errorf("missing Java constant DEFAULT_ID in:\n%s", got)
	}
	if strings.Contains(got, "OtherService.java") {
		t.Errorf("attached Java caller without import or same package:\n%s", got)
	}
}

func TestCallersKotlinAttachesTopLevelAndConstantCaller(t *testing.T) {
	auth := `package com.acme.auth

fun verifyToken(token: String, maxAge: Int): Boolean {
    return token.isNotEmpty() && maxAge > 0
}
`
	api := `package com.acme.api

import com.acme.auth.verifyToken

const val MAX_AGE = 300

fun checkRequest(tok: String): Boolean {
    return verifyToken(tok, MAX_AGE)
}
`
	tree := fakeTree{
		"src/main/kotlin/com/acme/auth/Auth.kt": auth,
		"src/main/kotlin/com/acme/api/Api.kt":   api,
	}
	plan := assembleCallers(t, tree, true, modifiedFile("src/main/kotlin/com/acme/auth/Auth.kt", auth, 4))
	got := strings.Join(callerNames(plan), "\n")
	if !strings.Contains(got, "Api.kt:checkRequest calls Auth.verifyToken") {
		t.Errorf("missing Kotlin caller in:\n%s", got)
	}
	if !strings.Contains(got, "MAX_AGE") {
		t.Errorf("missing Kotlin constant MAX_AGE in:\n%s", got)
	}
}

func TestCallersRubyAttachesRequiredCallerAndConstant(t *testing.T) {
	billing := `class Billing
  def charge(amount)
    amount * 100
  end
end
`
	checkout := `require_relative "billing"

DEFAULT_AMOUNT = 25

class Checkout
  def submit(billing)
    billing.charge(DEFAULT_AMOUNT)
  end
end
`
	unrelated := `class Unrelated
  def submit(x)
    x.charge(1)
  end
end
`
	tree := fakeTree{
		"lib/billing.rb":   billing,
		"lib/checkout.rb":  checkout,
		"lib/unrelated.rb": unrelated,
	}
	plan := assembleCallers(t, tree, true, modifiedFile("lib/billing.rb", billing, 3))
	got := strings.Join(callerNames(plan), "\n")
	if !strings.Contains(got, "lib/checkout.rb:submit calls Billing.charge") {
		t.Errorf("missing Ruby caller in:\n%s", got)
	}
	if !strings.Contains(got, "DEFAULT_AMOUNT") {
		t.Errorf("missing Ruby constant DEFAULT_AMOUNT in:\n%s", got)
	}
	if strings.Contains(got, "lib/unrelated.rb") {
		t.Errorf("attached Ruby caller without require or constant match:\n%s", got)
	}
}

func TestCallersCAttachesIncludedCallerAndDefineConstant(t *testing.T) {
	header := `int parse_port(const char *s, int fallback);
`
	impl := `#include "net.h"

int parse_port(const char *s, int fallback) {
    return s ? 8080 : fallback;
}
`
	server := `#include "net.h"

#define DEFAULT_PORT 8080

int start_server(const char *arg) {
    return parse_port(arg, DEFAULT_PORT);
}
`
	unrelated := `int start_other(const char *arg) {
    return parse_port(arg, 80);
}
`
	tree := fakeTree{
		"src/net.h":       header,
		"src/net.c":       impl,
		"src/server.c":    server,
		"src/unrelated.c": unrelated,
	}
	plan := assembleCallers(t, tree, true, modifiedFile("src/net.c", impl, 4))
	got := strings.Join(callerNames(plan), "\n")
	if !strings.Contains(got, "src/server.c:start_server calls net.parse_port") {
		t.Errorf("missing C caller in:\n%s", got)
	}
	if !strings.Contains(got, "DEFAULT_PORT") {
		t.Errorf("missing C constant DEFAULT_PORT in:\n%s", got)
	}
	if strings.Contains(got, "src/unrelated.c") {
		t.Errorf("attached C caller without header include:\n%s", got)
	}
}

func TestCppConstexprConstantAndStrictReceiverGuardsAcrossLanguages(t *testing.T) {
	// C++ constexpr constant must be extracted and attached to the caller.
	header := "int parse_port(const char *s);\n"
	impl := "#include \"net.hpp\"\nint parse_port(const char *s) {\n    return 80;\n}\n"
	caller := "#include \"net.hpp\"\nstatic constexpr const char *DEFAULT_ADDR = \"8080\";\nint boot() {\n    return parse_port(DEFAULT_ADDR);\n}\n"
	plan := assembleCallers(t, map[string]string{
		"src/net.hpp":  header,
		"src/net.cpp":  impl,
		"src/boot.cpp": caller,
	}, true, modifiedFile("src/net.cpp", impl, 3))
	got := strings.Join(callerNames(plan), "\n")
	if !strings.Contains(got, "DEFAULT_ADDR") {
		t.Errorf("missing C++ constexpr constant DEFAULT_ADDR in:\n%s", got)
	}

	// Java file in same package calling unrelated .charge() without naming BillingService must not attach.
	billing := "package com.acme;\npublic class BillingService {\n    public int charge(int cents) { return cents; }\n}\n"
	unrelatedJava := "package com.acme;\npublic class Battery {\n    // unrelated to BillingService\n    public void run(Cell c) { c.charge(5); }\n}\n"
	jplan := assembleCallers(t, map[string]string{
		"src/BillingService.java": billing,
		"src/Battery.java":        unrelatedJava,
	}, true, modifiedFile("src/BillingService.java", billing, 3))
	if got := strings.Join(callerNames(jplan), "\n"); strings.Contains(got, "Battery.java") {
		t.Errorf("Java receiver guard failed open on comment mention:\n%s", got)
	}

	// Ruby file mentioning Billing only in a comment must not attach unrelated .charge call.
	rbDef := "class Billing\n  def charge(amount)\n    amount\n  end\nend\n"
	rbUnrelated := "require_relative 'billing'\n# Note: not using Billing here\ndef run(battery)\n  battery.charge(1)\nend\n"
	rbPlan := assembleCallers(t, map[string]string{
		"lib/billing.rb": rbDef,
		"lib/battery.rb": rbUnrelated,
	}, true, modifiedFile("lib/billing.rb", rbDef, 3))
	if got := strings.Join(callerNames(rbPlan), "\n"); strings.Contains(got, "battery.rb") {
		t.Errorf("Ruby receiver guard failed open on comment mention:\n%s", got)
	}

	// Rust file mentioning Client only in a comment must not attach unrelated .send() call.
	rsDef := "pub struct Client;\nimpl Client {\n    pub fn send(&self) {}\n}\n"
	rsUnrelated := "use crate::net;\n// Not using Client here\npub fn run(ch: &Channel) {\n    ch.send();\n}\n"
	rsPlan := assembleCallers(t, map[string]string{
		"src/net.rs":   rsDef,
		"src/other.rs": rsUnrelated,
	}, true, modifiedFile("src/net.rs", rsDef, 3))
	if got := strings.Join(callerNames(rsPlan), "\n"); strings.Contains(got, "other.rs") {
		t.Errorf("Rust receiver guard failed open on comment mention:\n%s", got)
	}
}
