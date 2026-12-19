#!/usr/bin/env bash
# Sourced by action.yml. Turns the server, gateway, notary, insights and
# observability inputs into the flags and environment `nitpick` takes, and
# refuses combinations the CLI would refuse later, with a message that names
# the Action input rather than the CLI flag.
#
# It lives here and not inline so a test can drive it: the action's own step is
# only reachable by running a workflow.
#
# Inputs arrive as NITPICK_IN_* (set by the action from its inputs). Tokens are
# exported as NITPICK_NOTARY_TOKEN, NITPICK_INSIGHTS_TOKEN, and
# NITPICK_GATEWAY_TOKEN only when an input supplied one, so a token a workflow
# already put in the job environment is not overwritten by an empty input.
#
# Result: server_flags holds all server flags for review commands, and
# gateway_flags holds gateway flags for respond/autofix. Status is 0, or 2
# after an ::error:: line on stdout.

_nitpick_set() {
  local v="${!1-}"
  [ -n "$v" ] && [ "$v" != "false" ]
}

_nitpick_url_ok() {
  case "$1" in
    http://?* | https://?*) return 0 ;;
    *) return 1 ;;
  esac
}

action_server_flags() {
  server_flags=()
  gateway_flags=()
  local cmd="${NITPICK_COMMAND:-review}"
  local fork="${IS_FORK:-}"
  local s_url="${NITPICK_IN_SERVER_URL-}"
  local s_aud="${NITPICK_IN_OIDC_AUDIENCE-}"
  local g_on="${NITPICK_IN_GATEWAY-}"

  if [ -n "$s_url" ] && ! _nitpick_url_ok "$s_url"; then
    echo "::error::nitpick: server-url must be an http or https URL"
    return 2
  fi
  case "$g_on" in
    "" | true | false) ;;
    *)
      echo "::error::nitpick: gateway must be true or false"
      return 2
      ;;
  esac

  # --- gateway (supported by review, fast-review, deep-review, respond, autofix) ---
  local g_url="${NITPICK_IN_GATEWAY_URL-}"
  local g_token="${NITPICK_IN_GATEWAY_TOKEN-}"
  local g_aud="${NITPICK_IN_GATEWAY_OIDC_AUDIENCE-}"
  local have_g_token=""
  if [ -n "$g_token" ] || [ -n "${NITPICK_GATEWAY_TOKEN-}" ]; then have_g_token=1; fi

  if [ -z "$g_url" ] && [ "$g_on" = "true" ]; then
    if [ -n "$s_url" ]; then
      g_url="$s_url"
    else
      echo "::error::nitpick: gateway: true needs server-url or gateway-url"
      return 2
    fi
  fi

  if [ -z "$g_url" ]; then
    if [ -n "$g_token" ]; then
      echo "::error::nitpick: the gateway-token input needs gateway-url or server-url with gateway: true"
      return 2
    fi
    if [ -n "$g_aud" ]; then
      echo "::error::nitpick: the gateway-oidc-audience input needs gateway-url or server-url with gateway: true"
      return 2
    fi
  else
    if ! _nitpick_url_ok "$g_url"; then
      echo "::error::nitpick: gateway-url must be an http or https URL"
      return 2
    fi
    local eff_g_aud="${g_aud:-$s_aud}"
    if [ "$fork" = "true" ] && [ -z "$have_g_token" ]; then
      echo "::notice::nitpick: pull request from a fork has no gateway credential; running without the gateway"
    elif [ -z "$have_g_token" ] && [ -z "$eff_g_aud" ]; then
      echo "::error::nitpick: gateway needs gateway-token, gateway-oidc-audience, or oidc-audience"
      return 2
    else
      gateway_flags+=(-gateway "$g_url")
      if [ -n "$g_token" ]; then
        echo "::add-mask::$g_token"
        export NITPICK_GATEWAY_TOKEN="$g_token"
      fi
      if [ -n "$eff_g_aud" ] && [ -z "$have_g_token" ]; then
        gateway_flags+=(-gateway-oidc-audience "$eff_g_aud")
      fi
    fi
  fi

  server_flags+=(${gateway_flags+"${gateway_flags[@]}"})

  case "$cmd" in
    review | fast-review | deep-review) ;;
    *)
      local name
      for name in NITPICK_IN_NOTARY_URL NITPICK_IN_NOTARY_TOKEN NITPICK_IN_NOTARY_OIDC_AUDIENCE \
        NITPICK_IN_REQUIRE_NOTARY NITPICK_IN_FRESH NITPICK_IN_CLEAR_BY \
        NITPICK_IN_INSIGHTS_URL NITPICK_IN_INSIGHTS_TOKEN NITPICK_IN_INSIGHTS_OIDC_AUDIENCE NITPICK_IN_INSIGHTS_REPO; do
        if _nitpick_set "$name"; then
          echo "::warning::nitpick: the notary and insights inputs apply to review, fast-review and deep-review; ignored for $cmd"
          return 0
        fi
      done
      if [ -n "$s_aud" ] && [ -z "$g_url" ]; then
        echo "::error::nitpick: for $cmd the oidc-audience input needs gateway-url or server-url with gateway: true"
        return 2
      fi
      return 0
      ;;
  esac

  if [ -n "$s_aud" ] && [ -z "$s_url" ] && [ -z "${NITPICK_IN_NOTARY_URL-}" ] && [ -z "${NITPICK_IN_INSIGHTS_URL-}" ] && [ -z "$g_url" ]; then
    echo "::error::nitpick: the oidc-audience input needs server-url, notary-url, insights-url, or gateway-url"
    return 2
  fi

  # --- notary ---
  local n_url="${NITPICK_IN_NOTARY_URL:-$s_url}" n_token="${NITPICK_IN_NOTARY_TOKEN-}"
  local n_aud="${NITPICK_IN_NOTARY_OIDC_AUDIENCE:-$s_aud}" n_clear="${NITPICK_IN_CLEAR_BY-}"
  local have_n_token=""
  if [ -n "$n_token" ] || [ -n "${NITPICK_NOTARY_TOKEN-}" ]; then have_n_token=1; fi

  if [ -z "$n_url" ]; then
    local name
    for name in NITPICK_IN_NOTARY_TOKEN NITPICK_IN_NOTARY_OIDC_AUDIENCE NITPICK_IN_FRESH NITPICK_IN_CLEAR_BY; do
      if _nitpick_set "$name"; then
        local input="${name#NITPICK_IN_}"
        input="$(printf '%s' "$input" | tr 'A-Z_' 'a-z-')"
        echo "::error::nitpick: the $input input needs notary-url"
        return 2
      fi
    done
    if _nitpick_set NITPICK_IN_REQUIRE_NOTARY; then
      server_flags+=(-require-notary)
    fi
  else
    if ! _nitpick_url_ok "$n_url"; then
      echo "::error::nitpick: notary-url must be an http or https URL"
      return 2
    fi
    # A pull request from a fork gets no secrets, so a missing token there is
    # the platform and not a mistake. An identity token is not available to it
    # either, so only a real token counts on a fork.
    if [ "$fork" = "true" ] && [ -z "$have_n_token" ]; then
      echo "::notice::nitpick: pull request from a fork has no notary credential; running without the notary"
    elif [ -z "$have_n_token" ] && [ -z "$n_aud" ]; then
      echo "::error::nitpick: notary-url needs notary-token or notary-oidc-audience"
      return 2
    else
      server_flags+=(-notary "$n_url")
      if [ -n "$n_token" ]; then
        echo "::add-mask::$n_token"
        export NITPICK_NOTARY_TOKEN="$n_token"
      fi
      if [ -n "$n_aud" ] && [ -z "$have_n_token" ]; then
        server_flags+=(-notary-oidc-audience "$n_aud")
      fi
      if _nitpick_set NITPICK_IN_REQUIRE_NOTARY; then server_flags+=(-require-notary); fi
      if _nitpick_set NITPICK_IN_FRESH; then server_flags+=(-fresh); fi
      if [ -n "$n_clear" ]; then server_flags+=(-clear-by "$n_clear"); fi
    fi
  fi

  # --- insights ---
  local i_url="${NITPICK_IN_INSIGHTS_URL:-$s_url}" i_token="${NITPICK_IN_INSIGHTS_TOKEN-}"
  local i_aud="${NITPICK_IN_INSIGHTS_OIDC_AUDIENCE:-$s_aud}" i_repo="${NITPICK_IN_INSIGHTS_REPO-}"
  local have_i_token=""
  if [ -n "$i_token" ] || [ -n "${NITPICK_INSIGHTS_TOKEN-}" ]; then have_i_token=1; fi

  if [ -z "$i_url" ]; then
    if [ -n "$i_repo" ]; then
      echo "::error::nitpick: the insights-repo input needs insights-url"
      return 2
    fi
    if [ -n "$i_token" ]; then
      echo "::error::nitpick: the insights-token input needs insights-url"
      return 2
    fi
    if [ -n "${NITPICK_IN_INSIGHTS_OIDC_AUDIENCE-}" ]; then
      echo "::error::nitpick: the insights-oidc-audience input needs insights-url"
      return 2
    fi
    return 0
  fi
  if ! _nitpick_url_ok "$i_url"; then
    echo "::error::nitpick: insights-url must be an http or https URL"
    return 2
  fi
  if [ -z "$have_i_token" ] && [ -z "$i_aud" ]; then
    if [ "$fork" = "true" ]; then
      echo "::notice::nitpick: pull request from a fork has no insights credential; not reporting"
      return 0
    fi
    echo "::error::nitpick: insights-url needs insights-token or insights-oidc-audience"
    return 2
  fi
  if [ "$fork" = "true" ] && [ -z "$have_i_token" ]; then
    echo "::notice::nitpick: pull request from a fork has no insights credential; not reporting"
    return 0
  fi
  server_flags+=(-insights "$i_url")
  if [ -n "$i_token" ]; then
    echo "::add-mask::$i_token"
    export NITPICK_INSIGHTS_TOKEN="$i_token"
  fi
  if [ -n "$i_aud" ] && [ -z "$have_i_token" ]; then
    server_flags+=(-insights-oidc-audience "$i_aud")
  fi
  if [ -n "$i_repo" ]; then server_flags+=(-insights-repo "$i_repo"); fi
  return 0
}

# action_observability_env exports the variables internal/config reads to turn
# trace export on (see config.EnvObservabilityExporter). It applies to the
# commands built on the shared engine, and sets nothing when no exporter was
# asked for. respond and autofix build their own model clients and are not
# traced, which is said out loud rather than left as an exporter that is on and
# sends nothing. Status is 0, or 2 after an ::error::.
action_observability_env() {
  case "${NITPICK_COMMAND:-review}" in
    review | fast-review | deep-review) ;;
    *)
      if [ -n "${NITPICK_IN_OBS_EXPORTER-}" ]; then
        echo "::warning::nitpick: observability applies to review, fast-review and deep-review; ignored for ${NITPICK_COMMAND}"
      fi
      return 0
      ;;
  esac
  local exp="${NITPICK_IN_OBS_EXPORTER-}" fork="${IS_FORK:-}"
  local endpoint="${NITPICK_IN_OBS_ENDPOINT-}" headers="${NITPICK_IN_OBS_HEADERS-}"
  local lf_host="${NITPICK_IN_LANGFUSE_HOST-}" lf_pub="${NITPICK_IN_LANGFUSE_PUBLIC_KEY-}" lf_sec="${NITPICK_IN_LANGFUSE_SECRET_KEY-}"
  local capture="${NITPICK_IN_OBS_CAPTURE_CONTENT-}" ratio="${NITPICK_IN_OBS_SAMPLE_RATIO-}" service="${NITPICK_IN_OBS_SERVICE_NAME-}"

  if [ -z "$exp" ]; then
    local name
    for name in NITPICK_IN_OBS_ENDPOINT NITPICK_IN_OBS_HEADERS NITPICK_IN_LANGFUSE_HOST NITPICK_IN_LANGFUSE_PUBLIC_KEY \
      NITPICK_IN_LANGFUSE_SECRET_KEY NITPICK_IN_OBS_CAPTURE_CONTENT NITPICK_IN_OBS_SAMPLE_RATIO NITPICK_IN_OBS_SERVICE_NAME; do
      if [ -n "${!name-}" ]; then
        echo "::error::nitpick: observability inputs need observability-exporter"
        return 2
      fi
    done
    return 0
  fi

  case "$exp" in
    otlp)
      if [ -n "$lf_host$lf_pub$lf_sec" ]; then
        echo "::error::nitpick: the langfuse inputs belong to observability-exporter: langfuse"
        return 2
      fi
      if [ -z "$endpoint" ]; then
        echo "::error::nitpick: observability-exporter otlp needs observability-endpoint"
        return 2
      fi
      if ! _nitpick_url_ok "$endpoint"; then
        echo "::error::nitpick: observability-endpoint must be an http or https URL"
        return 2
      fi
      ;;
    langfuse)
      if [ -n "$endpoint$headers" ]; then
        echo "::error::nitpick: observability-endpoint and observability-headers belong to observability-exporter: otlp"
        return 2
      fi
      if [ -n "$lf_host" ] && ! _nitpick_url_ok "$lf_host"; then
        echo "::error::nitpick: langfuse-host must be an http or https URL"
        return 2
      fi
      if [ -z "$lf_pub" ] || [ -z "$lf_sec" ]; then
        # A fork pull request gets no secrets, which is the platform and not a
        # mistake; anywhere else a missing key is one.
        if [ "$fork" = "true" ]; then
          echo "::notice::nitpick: pull request from a fork has no Langfuse keys; not exporting traces"
          return 0
        fi
        echo "::error::nitpick: observability-exporter langfuse needs langfuse-public-key and langfuse-secret-key"
        return 2
      fi
      ;;
    *)
      echo "::error::nitpick: observability-exporter must be otlp or langfuse"
      return 2
      ;;
  esac

  case "$capture" in
    "" | true | false) ;;
    *)
      echo "::error::nitpick: observability-capture-content must be true or false"
      return 2
      ;;
  esac
  if [ -n "$ratio" ] && ! printf '%s' "$ratio" | grep -Eq '^(0(\.[0-9]+)?|1(\.0+)?|\.[0-9]+)$'; then
    echo "::error::nitpick: observability-sample-ratio must be a number from 0 to 1"
    return 2
  fi

  export NITPICK_OBSERVABILITY_EXPORTER="$exp"
  [ -n "$endpoint" ] && export NITPICK_OBSERVABILITY_ENDPOINT="$endpoint"
  if [ -n "$headers" ]; then
    echo "::add-mask::$headers"
    export NITPICK_OBSERVABILITY_HEADERS="$headers"
  fi
  [ -n "$lf_host" ] && export LANGFUSE_HOST="$lf_host"
  if [ -n "$lf_pub" ]; then
    echo "::add-mask::$lf_pub"
    export LANGFUSE_PUBLIC_KEY="$lf_pub"
  fi
  if [ -n "$lf_sec" ]; then
    echo "::add-mask::$lf_sec"
    export LANGFUSE_SECRET_KEY="$lf_sec"
  fi
  [ -n "$capture" ] && export NITPICK_OBSERVABILITY_CAPTURE_CONTENT="$capture"
  [ -n "$ratio" ] && export NITPICK_OBSERVABILITY_SAMPLE_RATIO="$ratio"
  [ -n "$service" ] && export NITPICK_OBSERVABILITY_SERVICE_NAME="$service"
  return 0
}
