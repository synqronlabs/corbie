#!/usr/bin/env bash
# Copyright 2026 Synqronlabs Private Limited
# SPDX-License-Identifier: AGPL-3.0-only

# Creates the local demo workspace, its mail configuration, and the simulated edge agent with its
# pools and addresses through the control-plane API.
#
# Nothing is inserted into Postgres: this script signs in as the Dex test user and drives the real
# resources, so the local golden path exercises the same code paths as a deployment. --edge makes
# the dev user a platform administrator and registers the edge as an operator would: pools and
# addresses, an agent enrolled with its token, and the addresses activated once the agent reports
# them (after `publish-dns.sh`, which publishes their PTR records). Run with --verify after
# `publish-dns.sh` and a scheduler restart to wait for DNS verification.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
state="$root/deploy/local/.state"
api="https://api.corbie.localhost:8443"
dex="https://dex.corbie.localhost:8443"
app="https://app.corbie.localhost:8443"
namespace=corbie
slug=demo
domain=demo.corbie.internal
# The simulated edge agent and its pools: name, stream type, and the address the agent binds
# (edge.binds in its configuration).
edge_agent=edge-local
edge_pools=("local-outbound transactional 192.0.2.10" "local-system system 192.0.2.11")

# shellcheck disable=SC1091
source "$state/env"

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

curl_common=(--insecure --silent --show-error
  --resolve "api.corbie.localhost:8443:127.0.0.1"
  --resolve "dex.corbie.localhost:8443:127.0.0.1"
  --resolve "app.corbie.localhost:8443:127.0.0.1")

fail() {
  echo "seed-demo: $*" >&2
  exit 1
}

header_location() {
  awk 'BEGIN{IGNORECASE=1} /^location:/{sub(/^[^:]*:[ \t]*/,""); sub(/\r$/,""); print; exit}' "$1"
}

# sign_in follows the Dex authorization-code flow as the dev user and prints a session token.
sign_in() {
  local verifier challenge location login_page code
  verifier="$(openssl rand -base64 48 | tr -d '\n=+/' | cut -c1-64)"
  challenge="$(printf '%s' "$verifier" | openssl dgst -sha256 -binary | openssl base64 | tr '+/' '-_' | tr -d '=')"

  for _ in $(seq 1 60); do
    code="$(curl "${curl_common[@]}" -o /dev/null -w '%{http_code}' "$api/v1/auth/providers")"
    [[ "$code" == 200 ]] && break
    sleep 2
  done
  [[ "$code" == 200 ]] || fail "the control-plane API did not become ready"

  for _ in $(seq 1 30); do
    curl "${curl_common[@]}" -c "$tmp/cookies" -b "$tmp/cookies" -D "$tmp/h1" -o /dev/null -G \
      "$api/v1/auth/providers/dex/start" \
      --data-urlencode "return_to=$app" \
      --data-urlencode "code_challenge=$challenge" \
      --data-urlencode "code_challenge_method=S256"
    location="$(header_location "$tmp/h1")"
    [[ -n "$location" ]] && break
    sleep 2
  done
  [[ -n "$location" ]] || fail "sign-in did not redirect to Dex"

  # Dex selects the local connector and then shows its login form.
  curl "${curl_common[@]}" -c "$tmp/cookies" -b "$tmp/cookies" -D "$tmp/h2" -o "$tmp/b2" "$location"
  location="$(header_location "$tmp/h2")"
  [[ -n "$location" ]] || fail "Dex did not select the local connector"
  curl "${curl_common[@]}" -c "$tmp/cookies" -b "$tmp/cookies" -D "$tmp/h3" -o "$tmp/b3" "$dex$location"
  location="$(header_location "$tmp/h3")"
  if [[ -n "$location" ]]; then
    curl "${curl_common[@]}" -c "$tmp/cookies" -b "$tmp/cookies" -D "$tmp/h4" -o "$tmp/b4" "$dex$location"
    login_page="$tmp/b4"
  else
    login_page="$tmp/b3"
  fi
  local form_action
  form_action="$(grep -o 'action="[^"]*"' "$login_page" | head -1 | sed 's/^action="//; s/"$//')"
  [[ -n "$form_action" ]] || fail "the Dex login form was not found"

  curl "${curl_common[@]}" -c "$tmp/cookies" -b "$tmp/cookies" -D "$tmp/h5" -o /dev/null -X POST \
    "$dex$form_action" \
    --data-urlencode "login=dev@corbie.localhost" \
    --data-urlencode "password=corbie-dev"
  location="$(header_location "$tmp/h5")"
  [[ -n "$location" ]] || fail "Dex refused the dev user's password"
  curl "${curl_common[@]}" -c "$tmp/cookies" -b "$tmp/cookies" -D "$tmp/h6" -o /dev/null "$dex$location"
  location="$(header_location "$tmp/h6")"
  [[ -n "$location" ]] || fail "Dex did not answer the sign-in callback"

  curl "${curl_common[@]}" -c "$tmp/cookies" -b "$tmp/cookies" -D "$tmp/h7" -o /dev/null "$location"
  location="$(header_location "$tmp/h7")"
  [[ -n "$location" ]] || fail "the control plane did not redirect to the dashboard"
  code="$(printf '%s' "$location" | sed -n 's/.*[?&]code=\([^&]*\).*/\1/p')"
  [[ -n "$code" ]] || fail "the sign-in redirect carried no code"

  curl "${curl_common[@]}" -D "$tmp/h8" -o "$tmp/b8" -X POST "$api/v1/auth/exchange" \
    -H 'content-type: application/json' \
    --data "{\"code\":\"$code\",\"code_verifier\":\"$verifier\"}"
  token="$(jq -r '.session_token // empty' "$tmp/b8")"
  [[ -n "$token" ]] || fail "the sign-in exchange returned no session token"
}

# api runs one request; API_STATUS and API_BODY hold the response.
api() {
  local method="$1" path="$2" data="${3:-}" code
  local args=(-X "$method" "$api$path" -H "authorization: Bearer $token" -H 'content-type: application/json')
  if [[ -n "$data" ]]; then
    args+=(--data "$data")
  fi
  code="$(curl "${curl_common[@]}" -o "$tmp/body" -w '%{http_code}' "${args[@]}")"
  API_STATUS="$code"
  API_BODY="$(cat "$tmp/body")"
}

expect() {
  local wanted="$1" what="$2"
  case "$API_STATUS" in
    "$wanted") ;;
    *) fail "$what answered $API_STATUS: $API_BODY" ;;
  esac
}

set_env() {
  local name="$1" value="$2"
  if grep -q "^$name=" "$state/env"; then
    local escaped
    escaped="$(printf '%s' "$value" | sed 's/[&|\\]/\\&/g')"
    sed -i "s|^$name=.*|$name=$escaped|" "$state/env"
  else
    printf '%s=%s\n' "$name" "$value" >> "$state/env"
  fi
}

ensure_workspace() {
  api POST /v1/workspaces "{\"slug\":\"$slug\"}"
  case "$API_STATUS" in
    201) ;;
    409)
      api GET "/v1/tenants/$slug"
      expect 200 "read the existing workspace"
      ;;
    *) fail "create workspace answered $API_STATUS: $API_BODY" ;;
  esac
  DEMO_TENANT_ID="$(jq -r '.id' <<< "$API_BODY")"
}

ensure_domain() {
  api POST "/v1/tenants/$slug/domains" "{\"domain_name\":\"$domain\"}"
  case "$API_STATUS" in
    200 | 201 | 202) ;;
    409)
      api GET "/v1/tenants/$slug/domains?q=$domain"
      expect 200 "read the existing domain"
      API_BODY="$(jq -c --arg name "$domain" '.[] | select(.domain_name == $name)' <<< "$API_BODY")"
      ;;
    *) fail "create domain answered $API_STATUS: $API_BODY" ;;
  esac
  DEMO_DOMAIN_ID="$(jq -r '.id' <<< "$API_BODY")"
  [[ -n "$DEMO_DOMAIN_ID" && "$DEMO_DOMAIN_ID" != null ]] || fail "the domain has no id"
}

listener_id() {
  local display="$1"
  api GET "/v1/tenants/$slug/listeners?page_size=100"
  expect 200 "list listeners"
  jq -r --arg name "$display" '.[] | select(.display_name == $name) | .id' <<< "$API_BODY" | head -1
}

ensure_listener() {
  local display="$1" type="$2" id
  id="$(listener_id "$display")"
  if [[ -z "$id" ]]; then
    api POST "/v1/tenants/$slug/listeners" \
      "{\"display_name\":\"$display\",\"listener_type\":\"$type\",\"stream_type\":\"transactional\"}"
    expect 201 "create the $type listener"
    id="$(jq -r '.id' <<< "$API_BODY")"
  fi
  printf '%s' "$id"
}

ensure_sending_policy() {
  local listener="$1"
  api PUT "/v1/tenants/$slug/listeners/$listener/sending-domain-policy" \
    "$(jq -nc --arg id "$DEMO_DOMAIN_ID" '{grants: [{domain_id: $id}]}')"
  expect 200 "set the submission listener's sending-domain policy"
}

# ensure_notifications turns on the submission listener's client notifications, which is what
# creates its consumer on the client tier for `make dev-notify` to read.
ensure_notifications() {
  local listener="$1"
  api PUT "/v1/tenants/$slug/listeners/$listener/notifications" '{"enabled":true}'
  expect 200 "enable the submission listener's notifications"
}

ensure_credential() {
  local listener="$1" code username secret existing
  api GET "/v1/tenants/$slug/listeners/$listener/credentials"
  expect 200 "list listener credentials"
  if [[ "${SMTP_SUBMISSION_USERNAME:-}" != "" && "${SMTP_SUBMISSION_SECRET:-}" != "" ]] && jq -e 'length > 0' <<< "$API_BODY" > /dev/null; then
    return
  fi
  # A credential's secret is shown once. If the state file lost it, replace the credentials so
  # this run can capture one again.
  while read -r existing; do
    [[ -n "$existing" ]] || continue
    api DELETE "/v1/tenants/$slug/listeners/$listener/credentials/$existing"
    [[ "$API_STATUS" == 204 ]] || fail "delete stale listener credential answered $API_STATUS: $API_BODY"
  done < <(jq -r '.[].id' <<< "$API_BODY")
  api POST "/v1/tenants/$slug/listeners/$listener/credentials"
  expect 201 "create a listener credential"
  username="$(jq -r '.username' <<< "$API_BODY")"
  secret="$(jq -r '.secret' <<< "$API_BODY")"
  set_env SMTP_SUBMISSION_USERNAME "$username"
  set_env SMTP_SUBMISSION_SECRET "$secret"
  SMTP_SUBMISSION_USERNAME="$username"
  SMTP_SUBMISSION_SECRET="$secret"
}

ensure_template() {
  api POST "/v1/tenants/$slug/auto-reply-templates" "$(jq -nc \
    --arg ref local-auto-reply --arg domain "$domain" '{
      template_ref: $ref,
      display_name: "Local auto reply",
      from_address: ("noreply@" + $domain),
      subject: "Corbie received your message",
      text_body: "Thanks for testing the local Corbie inbound path."
    }')"
  case "$API_STATUS" in
    200 | 201) ;;
    409)
      api GET "/v1/tenants/$slug/auto-reply-templates/ref/local-auto-reply"
      expect 200 "read the auto-reply template"
      ;;
    *) fail "create the auto-reply template answered $API_STATUS: $API_BODY" ;;
  esac
  local template
  template="$(jq -r '.id' <<< "$API_BODY")"
  api PUT "/v1/tenants/$slug/auto-reply-templates/$template/active" '{"is_active":true}'
  expect 200 "activate the auto-reply template"
}

ensure_inbound_route() {
  local mta_listener="$1"
  api POST "/v1/tenants/$slug/inbound-routes" \
    "{\"mta_listener_id\":\"$mta_listener\",\"domain_name\":\"$domain\"}"
  case "$API_STATUS" in
    201) ;;
    409)
      api GET "/v1/tenants/$slug/inbound-routes?page_size=100"
      expect 200 "read the existing inbound route"
      API_BODY="$(jq -c --arg name "$domain" '.[] | select(.domain_name == $name)' <<< "$API_BODY")"
      ;;
    *) fail "create the inbound route answered $API_STATUS: $API_BODY" ;;
  esac
  DEMO_INBOUND_ROUTE_ID="$(jq -r '.id' <<< "$API_BODY")"
  [[ -n "$DEMO_INBOUND_ROUTE_ID" && "$DEMO_INBOUND_ROUTE_ID" != null ]] || fail "the inbound route has no id"
}

ensure_script() {
  local mta_listener="$1" revision source
  api GET "/v1/tenants/$slug/listeners/$mta_listener/script"
  if [[ "$API_STATUS" == 200 ]] && jq -e '.published != null' <<< "$API_BODY" > /dev/null; then
    return
  fi
  source='local deps = { template = { "local-auto-reply" }, endpoint = { "local-sink" } }
function handle(mail, corbie)
  corbie.http{ ref = "local-sink", body = "local-inbound" }
  return corbie.reply{ template = "local-auto-reply" }
end'
  api POST "/v1/tenants/$slug/listeners/$mta_listener/script/revisions" \
    "$(jq -nc --arg source "$source" '{source: $source}')"
  expect 201 "create the routing-script draft"
  revision="$(jq -r '.revision' <<< "$API_BODY")"
  api POST "/v1/tenants/$slug/listeners/$mta_listener/script/revisions/$revision/publish"
  expect 200 "publish the routing script"
}

ensure_webhook() {
  api POST "/v1/tenants/$slug/webhook-endpoints" "$(jq -nc '{
    webhook_ref: "local-sink",
    display_name: "Local dev sink",
    target_url: "https://sink.corbie.localhost:8443/webhooks"
  }')"
  case "$API_STATUS" in
    201) ;;
    409)
      api GET "/v1/tenants/$slug/webhook-endpoints/ref/local-sink"
      expect 200 "read the webhook endpoint"
      local endpoint
      endpoint="$(jq -r '.id' <<< "$API_BODY")"
      api POST "/v1/tenants/$slug/webhook-endpoints/$endpoint/rotate-secret"
      expect 200 "rotate the webhook signing secret"
      ;;
    *) fail "create the webhook endpoint answered $API_STATUS: $API_BODY" ;;
  esac
  local secret
  secret="$(jq -r '.signing_secret // empty' <<< "$API_BODY")"
  [[ -n "$secret" ]] || fail "the webhook response carried no signing secret"
  set_env WEBHOOK_SECRET "$secret"
  WEBHOOK_ENDPOINT_ID="$(jq -r '.id // empty' <<< "$API_BODY")"
  [[ -n "$WEBHOOK_ENDPOINT_ID" ]] || fail "the webhook response carried no endpoint id"
}

# ensure_webhook_subscription subscribes the sink's webhook to every event of the inbound
# listener, so dev-sink's GET /webhooks shows each accepted message's event. A subscription a
# previous run created answers 409 and is kept.
ensure_webhook_subscription() {
  local listener="$1"
  api POST "/v1/tenants/$slug/listeners/$listener/webhook-subscriptions" \
    "$(jq -nc --arg webhook "$WEBHOOK_ENDPOINT_ID" '{webhook_endpoint_id: $webhook, event_types: ["*"]}')"
  case "$API_STATUS" in
    201 | 409) ;;
    *) fail "subscribe the sink webhook to the inbound listener answered $API_STATUS: $API_BODY" ;;
  esac
}

verify_domain() {
  local deadline=$((SECONDS + 180))
  while ((SECONDS < deadline)); do
    api GET "/v1/tenants/$slug/domains/$DEMO_DOMAIN_ID"
    if [[ "$API_STATUS" == 200 ]] && [[ "$(jq -r '.status' <<< "$API_BODY")" == verified ]]; then
      return
    fi
    sleep 2
  done
  api GET "/v1/tenants/$slug/domains/$DEMO_DOMAIN_ID"
  fail "the domain did not verify: $API_BODY"
}

verify_route() {
  local deadline=$((SECONDS + 120))
  while ((SECONDS < deadline)); do
    api GET "/v1/tenants/$slug/inbound-routes/$DEMO_INBOUND_ROUTE_ID"
    if [[ "$API_STATUS" == 200 ]] && [[ "$(jq -r '.verification_status' <<< "$API_BODY")" == verified ]]; then
      echo "seed-demo: the demo workspace, domain, listeners, script, and webhook are verified"
      return
    fi
    sleep 2
  done
  fail "the inbound route did not verify: $API_BODY"
}

# grant_platform_admin makes the dev user a platform administrator, as an operator does with
# `corbie platform-admin`: a one-off copy of the migrate Job, which holds the database identity.
grant_platform_admin() {
  api GET /v1/me
  expect 200 "reading the dev user"
  [[ "$(jq -r '.user.is_platform_admin' <<< "$API_BODY")" == true ]] && return
  local user_id
  user_id="$(jq -r '.user.id' <<< "$API_BODY")"
  kubectl -n "$namespace" delete job platform-admin --ignore-not-found > /dev/null
  USER_ID="$user_id" yq 'select(.kind == "Job" and .metadata.name == "migrate")
    | .metadata.name = "platform-admin"
    | .spec.template.metadata.labels."app.kubernetes.io/name" = "platform-admin"
    | del(.spec.template.spec.initContainers)
    | .spec.template.spec.containers[0].args = ["platform-admin", "grant", strenv(USER_ID)]' \
    "$state/local.yaml" | kubectl -n "$namespace" apply -f - > /dev/null
  if ! kubectl -n "$namespace" wait --for=condition=complete job/platform-admin --timeout=180s > /dev/null; then
    kubectl -n "$namespace" logs job/platform-admin --tail=50 >&2 || true
    fail "the platform-admin grant did not finish"
  fi
  kubectl -n "$namespace" delete job platform-admin > /dev/null
}

# ensure_pool prints the ID of the named shared pool, creating it if it does not exist.
ensure_pool() {
  local name="$1" stream_type="$2" id
  api GET "/v1/platform/ip-pools?page_size=500"
  expect 200 "listing IP pools"
  id="$(jq -r --arg name "$name" '.[] | select(.name == $name) | .id' <<< "$API_BODY")"
  if [[ -z "$id" ]]; then
    api POST /v1/platform/ip-pools "{\"name\":\"$name\",\"stream_type\":\"$stream_type\"}"
    expect 201 "creating the $name pool"
    id="$(jq -r '.id' <<< "$API_BODY")"
  fi
  printf '%s' "$id"
}

# ensure_address prints the ID of the address in the pool, registering it if needed. The agent's
# report fills in its machine, PTR hostname, and FCrDNS check.
ensure_address() {
  local pool_id="$1" address="$2"
  api POST "/v1/platform/ip-pools/$pool_id/ip-addresses" "{\"ip_address\":\"$address\"}"
  case "$API_STATUS" in
    200 | 201) jq -r '.id' <<< "$API_BODY" ;;
    *) fail "adding $address to its pool answered $API_STATUS: $API_BODY" ;;
  esac
}

# ensure_edge_agent registers and enrolls the agent, keeping its seed in the state directory. An
# agent that is already active keeps its seed; if the seed was lost, the credential is rotated.
ensure_edge_agent() {
  local agent_id status seed=""
  api GET "/v1/platform/edge-agents?page_size=500"
  expect 200 "listing edge agents"
  agent_id="$(jq -r --arg name "$edge_agent" '.[] | select(.name == $name) | .id' <<< "$API_BODY")"
  status="$(jq -r --arg name "$edge_agent" '.[] | select(.name == $name) | .status' <<< "$API_BODY")"
  case "$status" in
    "")
      api POST /v1/platform/edge-agents "{\"name\":\"$edge_agent\"}"
      expect 201 "registering the edge agent"
      agent_id="$(jq -r '.agent.id' <<< "$API_BODY")"
      api POST /v1/edge-agents/enroll "$(jq -n --arg token "$(jq -r '.enrollment_token' <<< "$API_BODY")" '{token: $token}')"
      expect 200 "enrolling the edge agent"
      seed="$(jq -r '.nkey_seed' <<< "$API_BODY")"
      ;;
    active)
      if [[ "$(sed -n 's/^EDGE_AGENT_ID=//p' "$state/env" | tail -1)" != "$agent_id" || ! -s "$state/agent.nk" ]]; then
        api POST "/v1/platform/edge-agents/$agent_id/credential"
        expect 200 "rotating the edge agent's credential"
        seed="$(jq -r '.nkey_seed' <<< "$API_BODY")"
      fi
      ;;
    *) fail "the $edge_agent agent is $status; recreate the stack (make dev-down && make dev-up)" ;;
  esac
  if [[ -n "$seed" ]]; then
    (umask 077 && printf '%s\n' "$seed" > "$state/agent.nk")
    set_env EDGE_AGENT_ID "$agent_id"
  fi
  write_edge_config "$agent_id"
}

# write_edge_config writes the agent's configuration and seed for the edge Deployment and restarts it.
write_edge_config() {
  local agent_id="$1" config="$state/corbie-edge-config.yaml"
  cat > "$config" << YAML
edge:
  agent_id: $agent_id
  data_dir: /var/lib/corbie/edge
  nats:
    url: nats://nats.corbie.svc.cluster.local:4222
    tls_ca_file: /etc/nats/ca.crt
    tls_server_name: nats.corbie.svc.cluster.local
    seed_file: /run/corbie-edge/agent.nk
  binds:
    - public: 192.0.2.10
      bind: 0.0.0.0
    - public: 192.0.2.11
      bind: 0.0.0.0
  max_concurrent: 32
  max_in_flight_per_ip: 8
  delivery:
    allow_private_destinations: true
  probes:
    addr: ":8086"
YAML
  kubectl -n "$namespace" create configmap corbie-edge-config \
    --from-file=config.yaml="$config" --dry-run=client -o yaml | kubectl apply -f - > /dev/null
  kubectl -n "$namespace" create secret generic edge-seed \
    --from-file=agent.nk="$state/agent.nk" --dry-run=client -o yaml | kubectl apply -f - > /dev/null
  kubectl -n "$namespace" rollout restart deployment/edge > /dev/null
}

# activate_address activates an address once the agent has reported it with a passing FCrDNS check.
activate_address() {
  local pool_id="$1" address_id="$2" address="$3"
  for _ in $(seq 1 90); do
    api PUT "/v1/platform/ip-pools/$pool_id/ip-addresses/$address_id/status" '{"status":"active"}'
    [[ "$API_STATUS" == 200 ]] && return
    sleep 2
  done
  fail "$address did not become active ($API_STATUS: $API_BODY); check the edge agent's log"
}

# wait_for_pool waits for the control plane to converge the pool's stream and activate it.
wait_for_pool() {
  local pool_id="$1" name="$2"
  for _ in $(seq 1 60); do
    api GET "/v1/platform/ip-pools/$pool_id"
    [[ "$API_STATUS" == 200 && "$(jq -r '.status' <<< "$API_BODY")" == active ]] && return
    sleep 3
  done
  fail "the $name pool did not become active: $API_BODY"
}

seed_edge() {
  local entry name stream_type address pool_id address_id
  local -a pools=() addresses=() names=() ips=()
  grant_platform_admin
  for entry in "${edge_pools[@]}"; do
    read -r name stream_type address <<< "$entry"
    pool_id="$(ensure_pool "$name" "$stream_type")"
    address_id="$(ensure_address "$pool_id" "$address")"
    pools+=("$pool_id") addresses+=("$address_id") names+=("$name") ips+=("$address")
  done
  ensure_edge_agent
  for i in "${!pools[@]}"; do
    activate_address "${pools[$i]}" "${addresses[$i]}" "${ips[$i]}"
  done
  for i in "${!pools[@]}"; do
    wait_for_pool "${pools[$i]}" "${names[$i]}"
  done
  echo "seed-demo: the edge agent is enrolled and its pools are active"
}

wait_for_ready() {
  local code
  for _ in $(seq 1 90); do
    code="$(curl "${curl_common[@]}" -o /dev/null -w '%{http_code}' "$api/readyz")"
    [[ "$code" == 200 ]] && return
    sleep 2
  done
  fail "the control-plane API did not become ready"
}

load_session() {
  local token_file="$state/seed-token"
  if [[ -f "$token_file" ]]; then
    token="$(cat "$token_file")"
  else
    sign_in
    umask 077
    printf '%s' "$token" > "$token_file"
  fi
  DEMO_DOMAIN_ID="${DEMO_DOMAIN_ID:-$(sed -n 's/^DEMO_DOMAIN_ID=//p' "$state/env" | tail -1)}"
  DEMO_INBOUND_ROUTE_ID="${DEMO_INBOUND_ROUTE_ID:-$(sed -n 's/^DEMO_INBOUND_ROUTE_ID=//p' "$state/env" | tail -1)}"
}

case "${1:-}" in
  --verify-domain)
    load_session
    [[ -n "$DEMO_DOMAIN_ID" ]] || fail "the demo domain id is missing from $state/env"
    verify_domain
    ;;
  --verify)
    load_session
    [[ -n "$DEMO_DOMAIN_ID" && -n "$DEMO_INBOUND_ROUTE_ID" ]] || fail "the demo resource ids are missing from $state/env"
    verify_domain
    verify_route
    ;;
  --edge)
    load_session
    wait_for_ready
    seed_edge
    ;;
  --phase2)
    load_session
    [[ -n "$DEMO_DOMAIN_ID" ]] || fail "the demo domain id is missing from $state/env"
    ensure_template
    ensure_script "$(listener_id "Local inbound MTA")"
    ;;
  "")
    load_session
    wait_for_ready
    ensure_workspace
    set_env DEMO_TENANT_ID "$DEMO_TENANT_ID"
    ensure_domain
    set_env DEMO_DOMAIN_ID "$DEMO_DOMAIN_ID"
    submission_listener="$(ensure_listener "Local submission" submission)"
    mta_listener="$(ensure_listener "Local inbound MTA" mta)"
    ensure_sending_policy "$submission_listener"
    ensure_credential "$submission_listener"
    ensure_notifications "$submission_listener"
    set_env DEMO_SUBMISSION_LISTENER_ID "$submission_listener"
    ensure_inbound_route "$mta_listener"
    set_env DEMO_INBOUND_ROUTE_ID "$DEMO_INBOUND_ROUTE_ID"
    ensure_webhook
    ensure_webhook_subscription "$mta_listener"
    # The migration seeds a default limit profile; keep it and make every limit unlimited except
    # the per-listener and per-set caps that have finite defaults.
    PGPASSWORD="$PG_PASSWORD" kubectl -n "$namespace" exec -i deploy/postgres -- psql -v ON_ERROR_STOP=1 -U corbie -d corbie > /dev/null << SQL
UPDATE limit_profile_limits
SET max_submission_listeners = -1, max_mta_listeners = -1, max_domains = -1,
    max_inbound_routes = -1, max_listener_credentials = -1,
    max_listener_credentials_per_listener = -1,
    max_webhook_subscriptions_per_listener = -1, max_smtp_relays = -1,
    max_storage_integrations = -1, max_auto_reply_templates = -1,
    max_manual_tenant_suppressions = -1, max_recipient_sets = -1,
    max_recipient_set_members = -1, max_recipient_set_members_per_set = -1,
    max_dedicated_ip_leases = -1, max_dedicated_ip_addresses = -1
WHERE profile_id = (SELECT id FROM limit_profiles WHERE is_default);
SQL

    echo "seed-demo: created the demo workspace through the control-plane API"
    ;;
  *)
    fail "unknown argument ${1}"
    ;;
esac
