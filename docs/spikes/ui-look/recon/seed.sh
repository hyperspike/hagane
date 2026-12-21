#!/usr/bin/env bash
# Stand up Forgejo 17.0.4 in Docker on 127.0.0.1:3300 and seed it for the
# UI recon: users alice (admin) and bob, org acme with team backend, repos
# acme/hagane (this repo's history), acme/widgets (auto-init) and alice/empty,
# labels, a milestone, two issues, a PR from recon-ui with a review comment,
# a release and topics. Remove with: docker rm -f hagane-recon-forgejo
set -euo pipefail
NAME=hagane-recon-forgejo
F=http://localhost:3300
PASS=recon-pass-1234
REPO_ROOT=$(git -C "$(dirname "$0")" rev-parse --show-toplevel)
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT

docker run -d --name $NAME -p 127.0.0.1:3300:3000 \
  -e FORGEJO__database__DB_TYPE=sqlite3 \
  -e FORGEJO__security__INSTALL_LOCK=true \
  -e FORGEJO__server__ROOT_URL=$F/ \
  -e FORGEJO__server__HTTP_PORT=3000 \
  -e FORGEJO__service__DISABLE_REGISTRATION=true \
  codeberg.org/forgejo/forgejo:17.0.4-rootless >/dev/null
for _ in $(seq 1 60); do curl -sf $F/api/healthz >/dev/null && break; sleep 2; done

fj() { docker exec $NAME forgejo "$@"; }
fj admin user create --admin --username alice --password $PASS --email alice@example.test --must-change-password=false
fj admin user create --username bob --password $PASS --email bob@example.test --must-change-password=false
TOK=$(fj admin user generate-access-token --username alice --token-name seed --scopes all --raw | tail -1)
api() { local m=$1 p=$2; shift 2; curl -sf -o /dev/null -X "$m" -H "Authorization: token $TOK" -H 'Content-Type: application/json' "$F/api/v1$p" "$@"; }
get() { curl -sf -H "Authorization: token $TOK" "$F/api/v1$1"; }

api POST /orgs -d '{"username":"acme","full_name":"Acme Corp","description":"Widgets and gadgets","visibility":"public"}'
api POST /orgs/acme/teams -d '{"name":"backend","permission":"write","units":["repo.code","repo.issues","repo.pulls"]}'
api POST /orgs/acme/repos -d '{"name":"hagane","description":"The forge, mirrored for UI recon"}'
api POST /orgs/acme/repos -d '{"name":"widgets","description":"A small repo with a README","auto_init":true,"readme":"Default","license":"MIT","gitignores":"Go"}'
api POST /user/repos -d '{"name":"empty","private":true}'

git clone -q --bare "$REPO_ROOT" "$WORK/mirror"
git -C "$WORK/mirror" push -q --mirror "http://alice:$PASS@localhost:3300/acme/hagane.git"

TEAM=$(get /orgs/acme/teams | python3 -c 'import sys,json;print([t["id"] for t in json.load(sys.stdin) if t["name"]=="backend"][0])')
api PUT /teams/$TEAM/members/bob
api PUT /teams/$TEAM/repos/acme/hagane
for l in bug:ee0701 enhancement:84b6eb agent:7c3aed security:d93f0b; do
  api POST /repos/acme/hagane/labels -d "{\"name\":\"${l%%:*}\",\"color\":\"#${l##*:}\"}"
done
api POST /repos/acme/hagane/milestones -d '{"title":"S2","description":"Skeleton"}'

b64() { python3 -c 'import sys,base64;print(base64.b64encode(sys.stdin.buffer.read()).decode())'; }
C=$(printf '# Recon\n\nA change on a branch.\n' | b64)
api POST /repos/acme/hagane/contents/RECON.md -d "{\"content\":\"$C\",\"message\":\"docs: add RECON.md\",\"branch\":\"main\",\"new_branch\":\"recon-ui\"}"
SHA=$(get "/repos/acme/hagane/contents/README.md?ref=recon-ui" | python3 -c 'import sys,json;print(json.load(sys.stdin)["sha"])')
NEW=$(get "/repos/acme/hagane/raw/README.md?ref=recon-ui" | sed 's/stage S2 in progress\./stage S2, UI recon started./' | b64)
api PUT /repos/acme/hagane/contents/README.md -d "{\"content\":\"$NEW\",\"sha\":\"$SHA\",\"message\":\"README: note the UI recon\",\"branch\":\"recon-ui\"}"

api POST /repos/acme/hagane/issues -d '{"title":"SPA shell renders the repo home","body":"The S2 exit criterion.\n\n- [ ] header\n- [ ] tree\n- [x] recon","labels":[1,2],"milestone":1,"assignees":["bob"]}'
api POST /repos/acme/hagane/issues/1/comments -d '{"body":"Looks right. `make all` passes."}'
api POST /repos/acme/hagane/issues -d '{"title":"Contrast of muted text in dark theme","body":"Check against WCAG 2.2 AA.","labels":[4]}'
api POST /repos/acme/hagane/pulls -d '{"title":"docs: UI recon notes","head":"recon-ui","base":"main","body":"Adds RECON.md and touches the README.","labels":[3],"assignees":["bob"]}'
api POST /repos/acme/hagane/pulls/3/reviews -d '{"event":"COMMENT","body":"One nit.","comments":[{"path":"RECON.md","new_position":3,"body":"Say which pages."}]}'
api POST /repos/acme/hagane/releases -d '{"tag_name":"v0.1.0","name":"v0.1.0","body":"First recon release.","target_commitish":"main"}'
api PUT /repos/acme/hagane/topics -d '{"topics":["forge","go","vue"]}'
echo "Forgejo is up at $F (alice / $PASS)"
