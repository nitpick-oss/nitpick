#!/usr/bin/env bash
# Drives scripts/action-server.sh the way action.yml does, one case per
# behaviour. Each case runs in a subshell with a clean NITPICK_IN_* environment.
set -uo pipefail
# action-server.sh is sourced below with `source=/dev/null`: shellcheck checks it
# on its own, and a directive that names the file only resolves under `-x`, which
# the repository's analyzer gate does not pass.
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
fail=0

# run NAME EXPECTED_STATUS EXPECTED_SUBSTRING|- [VAR=value ...]
# Prints the flags the function built after "flags:" so a case can assert them.
run() {
  local label="$1" want_status="$2" want="$3"
  shift 3
  local out status
  out="$(
    # Clear everything the action sets, so a case names what it needs.
    while IFS= read -r v; do unset "$v"; done < <(compgen -v | grep -E '^(NITPICK_IN_|NITPICK_NOTARY_TOKEN$|NITPICK_INSIGHTS_TOKEN$|NITPICK_GATEWAY_TOKEN$|NITPICK_OBSERVABILITY_|LANGFUSE_|IS_FORK$|NITPICK_COMMAND$)')
    for kv in "$@"; do export "${kv?}"; done
    # shellcheck source=/dev/null
    . "$here/action-server.sh"
    action_server_flags
    s1=$?
    if [ "$s1" -eq 0 ]; then action_observability_env; s1=$?; fi
    echo "status:$s1"
    echo "flags:${server_flags[*]-}"
    echo "gateway:${gateway_flags[*]-}"
    echo "env:NOTARY_TOKEN=${NITPICK_NOTARY_TOKEN-} INSIGHTS_TOKEN=${NITPICK_INSIGHTS_TOKEN-} GATEWAY_TOKEN=${NITPICK_GATEWAY_TOKEN-} EXPORTER=${NITPICK_OBSERVABILITY_EXPORTER-} ENDPOINT=${NITPICK_OBSERVABILITY_ENDPOINT-} LF_SECRET=${LANGFUSE_SECRET_KEY-}"
  )"
  status="$(printf '%s\n' "$out" | sed -n 's/^status://p' | tail -1)"
  if [ "$status" != "$want_status" ]; then
    echo "FAIL $label: status $status, want $want_status"
    printf '%s\n' "$out" | sed 's/^/    /'
    fail=1
    return
  fi
  if [ "$want" != "-" ] && ! printf '%s\n' "$out" | grep -qF -- "$want"; then
    echo "FAIL $label: output lacks: $want"
    printf '%s\n' "$out" | sed 's/^/    /'
    fail=1
    return
  fi
  echo "ok   $label"
}

# absent NAME SUBSTRING [VAR=value ...]: the output must NOT contain SUBSTRING.
absent() {
  local label="$1" unwanted="$2"
  shift 2
  local out
  out="$(
    while IFS= read -r v; do unset "$v"; done < <(compgen -v | grep -E '^(NITPICK_IN_|NITPICK_NOTARY_TOKEN$|NITPICK_INSIGHTS_TOKEN$|NITPICK_GATEWAY_TOKEN$|NITPICK_OBSERVABILITY_|LANGFUSE_|IS_FORK$|NITPICK_COMMAND$)')
    for kv in "$@"; do export "${kv?}"; done
    # shellcheck source=/dev/null
    . "$here/action-server.sh"
    action_server_flags
    action_observability_env
    echo "flags:${server_flags[*]-}"
    env | grep -E '^(NITPICK_NOTARY_TOKEN|NITPICK_INSIGHTS_TOKEN|NITPICK_GATEWAY_TOKEN|NITPICK_OBSERVABILITY_|LANGFUSE_)' || true
  )"
  if printf '%s\n' "$out" | grep -qF -- "$unwanted"; then
    echo "FAIL $label: output contains: $unwanted"
    printf '%s\n' "$out" | sed 's/^/    /'
    fail=1
    return
  fi
  echo "ok   $label"
}

# Silence (Rule 10): nothing set builds nothing, for the stated reason.
run "nothing set adds no flags and no env" 0 "flags:" 
absent "nothing set exports no credential" "TOKEN=" 

# Notary.
run "notary url and token" 0 "flags:-notary https://np.example" NITPICK_IN_NOTARY_URL=https://np.example NITPICK_IN_NOTARY_TOKEN=npt_x
run "notary token reaches the environment" 0 "NOTARY_TOKEN=npt_x" NITPICK_IN_NOTARY_URL=https://np.example NITPICK_IN_NOTARY_TOKEN=npt_x
run "notary url with oidc audience only" 0 "-notary-oidc-audience np" NITPICK_IN_NOTARY_URL=https://np.example NITPICK_IN_NOTARY_OIDC_AUDIENCE=np
run "a token already in the job env beats the audience" 0 "flags:-notary https://np.example" NITPICK_IN_NOTARY_URL=https://np.example NITPICK_IN_NOTARY_OIDC_AUDIENCE=np NITPICK_NOTARY_TOKEN=job
run "a token already in the job env survives an empty input" 0 "NOTARY_TOKEN=job" NITPICK_IN_NOTARY_URL=https://np.example NITPICK_NOTARY_TOKEN=job
run "notary url without any credential" 2 "needs notary-token or notary-oidc-audience" NITPICK_IN_NOTARY_URL=https://np.example
run "notary url that is not http" 2 "http or https" NITPICK_IN_NOTARY_URL=np.example NITPICK_IN_NOTARY_TOKEN=x
run "fresh without a notary" 2 "fresh input needs notary-url" NITPICK_IN_FRESH=true
run "false is the same as unset" 0 "flags:" NITPICK_IN_FRESH=false
run "audience without a notary" 2 "notary-oidc-audience input needs notary-url" NITPICK_IN_NOTARY_OIDC_AUDIENCE=np
run "require-notary alone is allowed" 0 "flags:-require-notary" NITPICK_IN_REQUIRE_NOTARY=true
run "fresh and clear-by pass through" 0 "-fresh -clear-by ci" NITPICK_IN_NOTARY_URL=https://np.example NITPICK_IN_NOTARY_TOKEN=x NITPICK_IN_FRESH=true NITPICK_IN_CLEAR_BY=ci
run "a fork with no token runs without the notary" 0 "running without the notary" NITPICK_IN_NOTARY_URL=https://np.example NITPICK_IN_NOTARY_OIDC_AUDIENCE=np IS_FORK=true
absent "a fork with no token gets no notary flag" "-notary https" NITPICK_IN_NOTARY_URL=https://np.example NITPICK_IN_NOTARY_OIDC_AUDIENCE=np IS_FORK=true

# Insights.
run "insights url and token" 0 "flags:-insights https://np.example" NITPICK_IN_INSIGHTS_URL=https://np.example NITPICK_IN_INSIGHTS_TOKEN=npt_i
run "insights url with oidc audience" 0 "-insights https://np.example -insights-oidc-audience np" NITPICK_IN_INSIGHTS_URL=https://np.example NITPICK_IN_INSIGHTS_OIDC_AUDIENCE=np
run "insights oidc audience without url" 2 "insights-oidc-audience input needs insights-url" NITPICK_IN_INSIGHTS_OIDC_AUDIENCE=np
run "insights repo passes through" 0 "-insights-repo o/r" NITPICK_IN_INSIGHTS_URL=https://np.example NITPICK_IN_INSIGHTS_TOKEN=x NITPICK_IN_INSIGHTS_REPO=o/r
run "insights url without a token" 2 "needs insights-token" NITPICK_IN_INSIGHTS_URL=https://np.example
run "insights repo without a url" 2 "insights-repo input needs insights-url" NITPICK_IN_INSIGHTS_REPO=o/r
run "a fork with no insights token skips reporting" 0 "not reporting" NITPICK_IN_INSIGHTS_URL=https://np.example IS_FORK=true
run "a fork with insights oidc skips reporting" 0 "not reporting" NITPICK_IN_INSIGHTS_URL=https://np.example NITPICK_IN_INSIGHTS_OIDC_AUDIENCE=np IS_FORK=true
absent "a fork with insights oidc gets no insights flag" "-insights https" NITPICK_IN_INSIGHTS_URL=https://np.example NITPICK_IN_INSIGHTS_OIDC_AUDIENCE=np IS_FORK=true

# Unified zero-secret inputs.
run "unified server-url and oidc-audience wires notary and insights" 0 "flags:-notary https://np.example -notary-oidc-audience np -insights https://np.example -insights-oidc-audience np" NITPICK_IN_SERVER_URL=https://np.example NITPICK_IN_OIDC_AUDIENCE=np
absent "unified server-url without gateway does not add gateway flag" "-gateway" NITPICK_IN_SERVER_URL=https://np.example NITPICK_IN_OIDC_AUDIENCE=np
run "unified zero-secret server-url with gateway true wires all three" 0 "flags:-gateway https://np.example -gateway-oidc-audience np -notary https://np.example -notary-oidc-audience np -insights https://np.example -insights-oidc-audience np" NITPICK_IN_SERVER_URL=https://np.example NITPICK_IN_OIDC_AUDIENCE=np NITPICK_IN_GATEWAY=true
run "component-specific audience overrides unified oidc-audience" 0 "-gateway-oidc-audience gw-aud" NITPICK_IN_SERVER_URL=https://np.example NITPICK_IN_OIDC_AUDIENCE=np NITPICK_IN_GATEWAY=true NITPICK_IN_GATEWAY_OIDC_AUDIENCE=gw-aud
run "gateway token reaches environment and suppresses oidc audience" 0 "GATEWAY_TOKEN=npt_g" NITPICK_IN_GATEWAY_URL=https://np.example NITPICK_IN_GATEWAY_TOKEN=npt_g NITPICK_IN_GATEWAY_OIDC_AUDIENCE=np
absent "gateway token suppresses gateway oidc flag" "-gateway-oidc-audience" NITPICK_IN_GATEWAY_URL=https://np.example NITPICK_IN_GATEWAY_TOKEN=npt_g NITPICK_IN_GATEWAY_OIDC_AUDIENCE=np
run "gateway true without server or gateway url is refused" 2 "gateway: true needs server-url or gateway-url" NITPICK_IN_GATEWAY=true
run "gateway non-boolean is refused" 2 "gateway must be true or false" NITPICK_IN_GATEWAY=maybe
run "gateway without credential is refused" 2 "gateway needs gateway-token, gateway-oidc-audience, or oidc-audience" NITPICK_IN_GATEWAY_URL=https://np.example
run "gateway oidc audience without url is refused" 2 "gateway-oidc-audience input needs gateway-url" NITPICK_IN_GATEWAY_OIDC_AUDIENCE=np
run "orphan oidc-audience without any server url is refused" 2 "oidc-audience input needs server-url" NITPICK_IN_OIDC_AUDIENCE=np
run "invalid server-url is refused" 2 "server-url must be an http or https URL" NITPICK_IN_SERVER_URL=np.example NITPICK_IN_OIDC_AUDIENCE=np
run "a fork with unified oidc and gateway skips all server credentials" 0 "running without the gateway" NITPICK_IN_SERVER_URL=https://np.example NITPICK_IN_OIDC_AUDIENCE=np NITPICK_IN_GATEWAY=true IS_FORK=true
absent "a fork with unified oidc gets no gateway flag" "-gateway https" NITPICK_IN_SERVER_URL=https://np.example NITPICK_IN_OIDC_AUDIENCE=np NITPICK_IN_GATEWAY=true IS_FORK=true

# Other commands.
run "respond ignores the flags with a warning" 0 "ignored for respond" NITPICK_COMMAND=respond NITPICK_IN_NOTARY_URL=https://np.example NITPICK_IN_NOTARY_TOKEN=x
absent "respond gets no notary flag" "-notary https" NITPICK_COMMAND=respond NITPICK_IN_NOTARY_URL=https://np.example NITPICK_IN_NOTARY_TOKEN=x
run "respond keeps gateway flags for zero-secret OIDC" 0 "gateway:-gateway https://np.example -gateway-oidc-audience np" NITPICK_COMMAND=respond NITPICK_IN_SERVER_URL=https://np.example NITPICK_IN_OIDC_AUDIENCE=np NITPICK_IN_GATEWAY=true
run "respond refuses oidc-audience without gateway with actionable message" 2 "for respond the oidc-audience input needs gateway-url or server-url with gateway: true" NITPICK_COMMAND=respond NITPICK_IN_SERVER_URL=https://np.example NITPICK_IN_OIDC_AUDIENCE=np
run "autofix keeps gateway flags for zero-secret OIDC" 0 "gateway:-gateway https://np.example -gateway-oidc-audience np" NITPICK_COMMAND=autofix NITPICK_IN_SERVER_URL=https://np.example NITPICK_IN_OIDC_AUDIENCE=np NITPICK_IN_GATEWAY=true

# Observability.
run "otlp needs an endpoint" 2 "needs observability-endpoint" NITPICK_IN_OBS_EXPORTER=otlp
run "otlp exports the variables config reads" 0 "EXPORTER=otlp ENDPOINT=http://c:4318" NITPICK_IN_OBS_EXPORTER=otlp NITPICK_IN_OBS_ENDPOINT=http://c:4318
run "langfuse needs both keys" 2 "needs langfuse-public-key and langfuse-secret-key" NITPICK_IN_OBS_EXPORTER=langfuse NITPICK_IN_LANGFUSE_PUBLIC_KEY=pk
run "langfuse keys reach the environment" 0 "LF_SECRET=sk" NITPICK_IN_OBS_EXPORTER=langfuse NITPICK_IN_LANGFUSE_PUBLIC_KEY=pk NITPICK_IN_LANGFUSE_SECRET_KEY=sk
run "a fork with no langfuse keys does not export" 0 "not exporting traces" NITPICK_IN_OBS_EXPORTER=langfuse IS_FORK=true
absent "a fork with no langfuse keys sets no exporter" "NITPICK_OBSERVABILITY_EXPORTER" NITPICK_IN_OBS_EXPORTER=langfuse IS_FORK=true
run "unknown exporter" 2 "must be otlp or langfuse" NITPICK_IN_OBS_EXPORTER=datadog
run "settings without an exporter" 2 "need observability-exporter" NITPICK_IN_OBS_ENDPOINT=http://c:4318
run "otlp refuses langfuse inputs" 2 "belong to observability-exporter: langfuse" NITPICK_IN_OBS_EXPORTER=otlp NITPICK_IN_OBS_ENDPOINT=http://c NITPICK_IN_LANGFUSE_HOST=http://l
run "langfuse refuses otlp inputs" 2 "belong to observability-exporter: otlp" NITPICK_IN_OBS_EXPORTER=langfuse NITPICK_IN_OBS_ENDPOINT=http://c NITPICK_IN_LANGFUSE_PUBLIC_KEY=a NITPICK_IN_LANGFUSE_SECRET_KEY=b
run "capture content must be a boolean" 2 "must be true or false" NITPICK_IN_OBS_EXPORTER=otlp NITPICK_IN_OBS_ENDPOINT=http://c NITPICK_IN_OBS_CAPTURE_CONTENT=maybe
run "sample ratio above one" 2 "number from 0 to 1" NITPICK_IN_OBS_EXPORTER=otlp NITPICK_IN_OBS_ENDPOINT=http://c NITPICK_IN_OBS_SAMPLE_RATIO=1.5
run "sample ratio of a quarter" 0 "status:0" NITPICK_IN_OBS_EXPORTER=otlp NITPICK_IN_OBS_ENDPOINT=http://c NITPICK_IN_OBS_SAMPLE_RATIO=0.25
run "observability is ignored for respond with a warning" 0 "observability applies to review" NITPICK_COMMAND=respond NITPICK_IN_OBS_EXPORTER=otlp NITPICK_IN_OBS_ENDPOINT=http://c
absent "respond exports no observability variable" "NITPICK_OBSERVABILITY_EXPORTER" NITPICK_COMMAND=respond NITPICK_IN_OBS_EXPORTER=otlp NITPICK_IN_OBS_ENDPOINT=http://c

exit "$fail"
