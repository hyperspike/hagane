#!/bin/sh
# The demo's data, once Hagane is up (docker-compose.yml's seed service):
# the fixture's users in gitdb, the fixture's repos in gitdb, alice's
# first pushes (over git, through Hagane), Keycloak as acme's IdP, and a
# token runners register with. State is kept in /state, so a restarted stack skips what is done.
set -eu

PG=postgres://postgres:dev@postgres:5432
API=http://hagane:8080/api/v1
export HOME=/state/home
mkdir -p "$HOME"

export HAGANE_MIGRATE_DATABASE_URL="$PG/hagane?sslmode=disable" \
	HAGANE_GITDB_ADDR=hagane:9443 HAGANE_GITDB_INSECURE=1 HAGANE_GITDB_TOKEN="$(cat /state/forge-token)"
hagane sync-gitdb-users

gitdb login --server http://hagane:8443 --token "$(cat /state/gitdb-root-token)" >/dev/null
for repo in widgets site handbook; do
	if [ -z "$(psql -tAq "$PG/hagane" -c "SELECT gitdb_id FROM repos WHERE name = '$repo' AND gitdb_id IS NOT NULL")" ]; then
		id=$(gitdb repo create "acme/$repo" | jq -r .id)
		psql -q "$PG/hagane" -c "UPDATE repos SET gitdb_id = $id WHERE name = '$repo'"
		echo "acme/$repo is gitdb repo $id"
	fi
done

# alice's git token, from Hagane, as anyone gets one.
git_token() {
	curl -fsS -X POST -H 'Authorization: Bearer tok-alice' -H 'Content-Type: application/json' -d '{}' "$API/user/git-tokens"
}

# retry <command...>: runs it until it succeeds, 10 times at most. gitdb
# asks Hagane about every git request, and answers 503 "authorization is
# unavailable; retry" until it can reach it, just after a start.
retry() {
	n=0
	until "$@"; do
		n=$((n + 1))
		[ "$n" -lt 10 ] || return 1
		sleep 2
	done
}

# push <repo> <dir>: commits dir's files to repo's main as alice, unless main exists.
push() {
	t=$(git_token)
	url="http://$(echo "$t" | jq -r .username):$(echo "$t" | jq -r .token)@hagane:8080/acme/$1.git"
	# An error here stops the seed (set -e): it isn't an empty repo.
	main=$(retry git ls-remote "$url" refs/heads/main)
	if [ -n "$main" ]; then
		return
	fi
	w=$(mktemp -d)
	cp -R "$2/." "$w"
	git -C "$w" init -q -b main
	git -C "$w" add -A
	git -C "$w" -c user.name=Alice -c user.email=alice@acme.example commit -qm "$3"
	retry git -C "$w" push -q "$url" main
	rm -rf "$w"
	echo "pushed acme/$1"
}

d=$(mktemp -d)
mkdir -p "$d/widgets/.github/workflows" "$d/site" "$d/handbook"
cat >"$d/widgets/README.md" <<'MD'
# widgets

The demo's repo with Actions: CI runs on every push to main and every pull
request, on the stack's forgejo-runner, and keeps a cache in Hagane.
MD
cat >"$d/widgets/.github/workflows/ci.yml" <<'YAML'
name: CI
on:
  push:
    branches: [main]
  pull_request:
  workflow_dispatch:
jobs:
  test:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - uses: actions/cache@v4
        with:
          path: .demo-cache
          key: demo-${{ github.run_id }}
          restore-keys: demo-
      - name: Count the runs this cache has seen
        run: |
          mkdir -p .demo-cache
          date -u >> .demo-cache/runs.txt
          echo "runs so far:"
          cat .demo-cache/runs.txt
      - run: ls -la
YAML
printf '# site\n\nA public repo.\n' >"$d/site/README.md"
printf '# handbook\n\nAn internal repo: everyone in the enterprise reads it.\n' >"$d/handbook/README.md"
push widgets "$d/widgets" "Add CI"
push site "$d/site" "Start the site"
push handbook "$d/handbook" "Start the handbook"
rm -rf "$d"

# Keycloak signs acme's people in. Its users' ids are the fixture
# principals' (keycloak/hagane-realm.json), so they are the subjects.
if [ -z "$(psql -tAq "$PG/hagane" -c "SELECT 1 FROM identity_providers WHERE slug = 'keycloak'")" ]; then
	printf 'hagane-demo-secret\n' >/tmp/keycloak-secret
	HAGANE_SECRETS_KEY_FILE=/state/secrets.key hagane idp add keycloak --enterprise acme \
		--issuer "$HAGANE_KEYCLOAK_URL/realms/hagane" --client-id hagane --client-secret-file /tmp/keycloak-secret --name Keycloak
	rm /tmp/keycloak-secret
	psql -q -v ON_ERROR_STOP=1 "$PG/hagane" <<'SQL'
INSERT INTO external_identities (provider_id, subject, principal_id)
SELECT p.id, u.id::text, u.id FROM identity_providers p,
  (VALUES ('a11ce000-0000-4000-8000-000000000001'::uuid), ('b0b00000-0000-4000-8000-000000000002'),
          ('da7e0000-0000-4000-8000-000000000004')) AS u(id)
WHERE p.slug = 'keycloak';
SQL
	echo "Keycloak signs acme in"
fi

# A week-long token the runner registers with (for every acme repo).
if [ ! -f /state/runner-token ]; then
	curl -fsS -X POST -H 'Authorization: Bearer tok-alice' -H 'Content-Type: application/json' \
		-d '{"expires_in": 604800}' "$API/orgs/acme/actions/runners/registration-token" | jq -r .token >/state/runner-token
fi
echo "seeded"
