#!/usr/bin/env bash
# The settings of hyperspike/hagane on a Hagane instance, as docs/guides/protecting-a-repo.md
# explains them: the sessions' role and identity, the rulesets on main and on release tags, and
# (optionally) the push mirror to GitHub. Run it as the maintainer, signed in with hags
# (`hags auth login --url ...`), with enterprise.roles.write, org.members.write and admin on the
# repo. It is safe to run again: what exists is updated, not made twice.
#
#   ENTERPRISE=hyperspike MAINTAINER=dan docs/scripts/dogfood-settings.sh
#   DRY_RUN=1 ENTERPRISE=... MAINTAINER=... docs/scripts/dogfood-settings.sh   # print the calls
#
# Settings (environment):
#   ENTERPRISE         the enterprise's slug (required)
#   MAINTAINER         the login that alone may merge and tag (required)
#   OWNER, REPO        default hyperspike, hagane
#   SESSIONS_IDENTITY  user (option A, the default) or bot (option B: needs a Hagane change
#                      that isn't built, see the guide; without it the bot's pull requests get
#                      agent trust and no CI)
#   SESSIONS_LOGIN     the sessions' account, default hagane-sessions. For user, it must exist
#                      already: invite it as a local account in the browser (the guide says how).
#   SESSIONS_ROLE      the custom repo role's name, default session
#   REQUIRED_REF       a commit sha or refs/tags/NAME of hyperspike/hagane to pin the required
#                      workflows .forgejo/workflows/{ci,policy}.yaml to; unset leaves them out
#   GITHUB_MIRROR_TOKEN  a GitHub token with repo and workflow scopes; set, it adds the push
#                      mirror to https://github.com/$OWNER/$REPO.git (prune off)
#
# Needs hags and jq. Every call is hags api with the paths and fields of spec/.
set -euo pipefail

: "${ENTERPRISE:?set ENTERPRISE to the enterprise slug}"
: "${MAINTAINER:?set MAINTAINER to the maintainer login}"
OWNER=${OWNER:-hyperspike}
REPO=${REPO:-hagane}
SESSIONS_IDENTITY=${SESSIONS_IDENTITY:-user}
SESSIONS_LOGIN=${SESSIONS_LOGIN:-hagane-sessions}
SESSIONS_ROLE=${SESSIONS_ROLE:-session}
REQUIRED_REF=${REQUIRED_REF:-}
GITHUB_MIRROR_TOKEN=${GITHUB_MIRROR_TOKEN:-}
DRY_RUN=${DRY_RUN:-}

case $SESSIONS_IDENTITY in
user | bot) ;;
*) echo "SESSIONS_IDENTITY is user or bot" >&2; exit 2 ;;
esac
command -v hags >/dev/null || { echo "needs hags" >&2; exit 2; }
command -v jq >/dev/null || { echo "needs jq" >&2; exit 2; }

R="/repos/$OWNER/$REPO"

# call METHOD PATH [JSON]: one API call, or what it would be with DRY_RUN.
call() {
  local method=$1 path=$2 body=${3:-}
  if [ -n "$DRY_RUN" ]; then
    local shown=""
    [ -n "$body" ] && shown=" <<< $(jq -c 'if has("secret") then .secret = "***" else . end' <<<"$body")"
    echo "hags api -X $method $path$shown" >&2
    [ "$method" = GET ] && hags api "$path"
    return 0
  fi
  if [ -n "$body" ]; then
    hags api -X "$method" --input - "$path" <<<"$body"
  else
    hags api -X "$method" "$path"
  fi
}

# exists PATH: whether a GET of it succeeds.
exists() { hags api "$1" >/dev/null 2>&1; }

# 1. The sessions' role: what a session needs to push branches and open pull requests, and
# nothing that merges, labels, posts statuses, tags a release or deletes.
role=$(jq -n --arg name "$SESSIONS_ROLE" '{
  level: "repo", name: $name,
  description: "Claude Code sessions: push branches, open and comment on pull requests. No merge, labels, statuses or releases.",
  permissions: ["repo.metadata.read", "repo.contents.read", "repo.branches.write",
                "repo.issues.read", "repo.issues.create", "repo.pulls.read", "repo.pulls.create",
                "repo.actions.read", "repo.packages.read"]}')
# createRole and updateRole are x-passkey: required: while the enterprise requires passkeys, a
# token is refused them (passkey_required), and the browser has to do it.
role_by_hand() {
  echo "Couldn't $1 the role $SESSIONS_ROLE. If the answer was passkey_required, do it in the browser" >&2
  echo "(the enterprise's Roles page), a repo role with exactly these permissions, then run this again:" >&2
  jq -r '.permissions[]' <<<"$role" >&2
  exit 1
}
want=$(jq -c '.permissions | sort' <<<"$role")
if have=$(hags api "/enterprises/$ENTERPRISE/roles/repo/$SESSIONS_ROLE" 2>/dev/null); then
  if [ "$(jq -c '.permissions | sort' <<<"$have")" = "$want" ]; then
    echo "role $SESSIONS_ROLE: as it should be"
  else
    echo "role $SESSIONS_ROLE: setting its permissions"
    call PATCH "/enterprises/$ENTERPRISE/roles/repo/$SESSIONS_ROLE" "$(jq '{description, permissions}' <<<"$role")" >/dev/null ||
      role_by_hand change
  fi
else
  echo "role $SESSIONS_ROLE: creating"
  call POST "/enterprises/$ENTERPRISE/roles" "$role" >/dev/null || role_by_hand create
fi

# 2. The sessions' identity, a member of the org with that role on the repo.
if [ "$SESSIONS_IDENTITY" = bot ]; then
  echo "WARNING: a bot's runs get agent trust (internal/actions/trust.go): main's workflows, agent runners" >&2
  echo "only, so no CI with Docker. Option B needs a Hagane change that isn't built." >&2
  if ! exists "/orgs/$OWNER/bots/$SESSIONS_LOGIN"; then
    call POST "/orgs/$OWNER/bots" "$(jq -n --arg l "$SESSIONS_LOGIN" \
      '{login: $l, display_name: "Claude Code sessions", description: "Pushes branches and opens pull requests. Never merges."}')" >/dev/null
  fi
else
  if ! exists "/users/$SESSIONS_LOGIN"; then
    echo "No user $SESSIONS_LOGIN. Invite it as a local account in the browser (the enterprise's Local accounts page," >&2
    echo "not as an owner), enrol it, then run this again." >&2
    exit 1
  fi
  call PUT "/orgs/$OWNER/members/$SESSIONS_LOGIN" '{"role": "member"}' >/dev/null
fi
call PUT "$R/collaborators/$SESSIONS_LOGIN" "$(jq -n --arg r "$SESSIONS_ROLE" '{role: $r}')" >/dev/null
echo "$SESSIONS_LOGIN: member of $OWNER, $SESSIONS_ROLE on $OWNER/$REPO"

# 3. The rulesets.
# ruleset JSON: create it, or replace the one with its name.
ruleset() {
  local body=$1 name id
  name=$(jq -r .name <<<"$body")
  id=$(hags api "$R/rulesets?limit=100" | jq -r --arg n "$name" '.items[] | select(.name == $n) | .id' | head -n1)
  if [ -n "$id" ]; then
    echo "ruleset $name: updating $id"
    call PATCH "$R/rulesets/$id" "$body" >/dev/null
  else
    echo "ruleset $name: creating"
    call POST "$R/rulesets" "$body" >/dev/null
  fi
}

# main-protect: no bypass actors, so it holds for the maintainer too.
protect=$(jq -n '{
  name: "main-protect", target: "branch", enforcement: "active",
  conditions: {ref_name: {include: ["~DEFAULT_BRANCH"]}},
  rules: [
    {type: "pull_request", parameters: {required_approving_review_count: 0,
      dismiss_stale_reviews_on_push: true, required_review_thread_resolution: true}},
    {type: "deletion"},
    {type: "non_fast_forward"},
    {type: "required_linear_history"},
    {type: "workflow_policy", parameters: {agent_approval: "paths",
      agent_approval_paths: [".github/**", ".forgejo/**", "spec/permissions.yaml"]}}
  ],
  bypass_actors: []}')
if [ -n "$REQUIRED_REF" ]; then
  protect=$(jq --arg repo "$OWNER/$REPO" --arg ref "$REQUIRED_REF" '.rules += [{type: "required_workflows",
    parameters: {workflows: [
      {repository: $repo, path: ".forgejo/workflows/ci.yaml", ref: $ref},
      {repository: $repo, path: ".forgejo/workflows/policy.yaml", ref: $ref}]}}]' <<<"$protect")
else
  echo "REQUIRED_REF unset: main-protect has no required workflows yet" >&2
fi
ruleset "$protect"

# main-merge: nobody moves main, merges included (rules.Merge is refused by update), but the
# maintainer, its one bypass actor.
ruleset "$(jq -n --arg m "$MAINTAINER" '{
  name: "main-merge", target: "branch", enforcement: "active",
  conditions: {ref_name: {include: ["~DEFAULT_BRANCH"]}},
  rules: [{type: "update"}],
  bypass_actors: [{kind: "user", name: $m}]}')"

# tags-release: the mirror carries tags to GitHub, where release.yaml publishes any v* tag, and
# repo.branches.write makes tags. Only the maintainer makes, moves or deletes them.
ruleset "$(jq -n --arg m "$MAINTAINER" '{
  name: "tags-release", target: "tag", enforcement: "active",
  conditions: {ref_name: {include: ["v*"]}},
  rules: [{type: "creation"}, {type: "update"}, {type: "deletion"}, {type: "non_fast_forward"}],
  bypass_actors: [{kind: "user", name: $m}]}')"

# 4. The push mirror to GitHub (docs/guides/push-mirror.md). prune is off, so branches and tags
# made on GitHub (Dependabot's, or a fix during an outage) aren't deleted.
if [ -n "$GITHUB_MIRROR_TOKEN" ]; then
  url="https://github.com/$OWNER/$REPO.git"
  id=$(hags api "$R/mirrors" | jq -r --arg u "$url" '.items[] | select(.direction == "push" and .url == $u) | .id' | head -n1)
  if [ -n "$id" ]; then
    echo "push mirror to $url: updating $id"
    call PATCH "$R/mirrors/$id" "$(jq -n --arg s "$GITHUB_MIRROR_TOKEN" \
      '{username: "x-access-token", secret: $s, prune: false, enabled: true}')" >/dev/null
  else
    echo "push mirror to $url: creating"
    call POST "$R/mirrors" "$(jq -n --arg u "$url" --arg s "$GITHUB_MIRROR_TOKEN" \
      '{direction: "push", url: $u, username: "x-access-token", secret: $s, prune: false}')" >/dev/null
  fi
fi

echo "Done. Next: tokens for $SESSIONS_LOGIN (docs/guides/protecting-a-repo.md), and a look at the"
echo "repository's rulesets in the browser."
