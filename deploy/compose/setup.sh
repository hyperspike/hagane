#!/bin/sh
# The demo stack's setup steps (docker-compose.yml), each run once by a
# one-shot service. State (keys, tokens, ids) is kept in /state, so a
# restarted stack skips what is done. Development keys and passwords only.
#
#   setup.sh db          databases (hagane, gitdb, keycloak, codeboard), migrations, roles and keys
#   setup.sh gitdb       gitdb's root, Hagane's service account and issuer, and the acme org
#   setup.sh embeddings  the embedding model, pulled into Ollama and registered in the graph's
#                        database (the embeddings profile)
set -eu

PG=postgres://postgres:dev@postgres:5432
export HOME=/state/home
mkdir -p "$HOME"
umask 077

db() {
	for d in gitdb keycloak codeboard hagane_signals; do
		if ! psql -tAq "$PG/postgres" -c "SELECT 1 FROM pg_database WHERE datname = '$d'" | grep -q 1; then
			psql -q "$PG/postgres" -c "CREATE DATABASE $d"
		fi
	done
	GITDB_ADMIN_DSN="$PG/gitdb?sslmode=disable" gitdb-admin migrate up
	# gitdb's logins, as its own compose's bootstrap.sql makes them.
	psql -q -v ON_ERROR_STOP=1 "$PG/gitdb" <<'SQL'
ALTER ROLE gitdb_router PASSWORD 'dev';
ALTER ROLE gitdb_reconciler PASSWORD 'dev';
DO $$ BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'node_node1') THEN
    CREATE ROLE node_node1 LOGIN PASSWORD 'dev' IN ROLE gitdb_node;
  END IF;
END $$;
SQL
	# The code graph's database (codeboard) and the security signals'
	# (hagane_signals, beside hagane) are migrated with Hagane's.
	HAGANE_MIGRATE_DATABASE_URL="$PG/hagane?sslmode=disable" \
		HAGANE_GRAPH_MIGRATE_DATABASE_URL="$PG/codeboard?sslmode=disable" hagane migrate
	psql -q "$PG/hagane" -c "ALTER ROLE hagane_app LOGIN PASSWORD 'dev'"
	# The graph's logins, one per role hagane serve uses: the web's
	# (codeboard_app), analytics' (codeboard_graph) and embeddings'
	# (codeboard_worker).
	for l in app:graph_app graph:graph_analytics worker:graph_worker; do
		user=${l#*:}
		if ! psql -tAq "$PG/codeboard" -c "SELECT 1 FROM pg_roles WHERE rolname = '$user'" | grep -q 1; then
			HAGANE_GRAPH_MIGRATE_DATABASE_URL="$PG/codeboard?sslmode=disable" HAGANE_GRAPH_NEW_LOGIN_PASSWORD=dev \
				hagane graph create-login --role "${l%%:*}" --user "$user"
		fi
	done
	[ -f /state/secrets.key ] || hagane secrets keygen /state/secrets.key
	# The router's platform KEK (gitdb's scripts/dev-certs.sh makes it so).
	[ -f /state/platform.kek ] || printf 'v1 %s\n' "$(openssl rand -base64 32)" >/state/platform.kek
	# The router's SSH host key, for git over SSH (users' and deploy keys).
	[ -f /state/ssh_host_ed25519_key ] || openssl genpkey -algorithm ed25519 -out /state/ssh_host_ed25519_key
}

# again <command...>: runs a gitdb command that may have run before, in a
# setup cut short: "already exists" is success.
again() {
	if ! out=$("$@" 2>&1); then
		case "$out" in
		*"already exists"* | *AlreadyExists* | *"409"*) ;;
		*)
			echo "$out" >&2
			return 1
			;;
		esac
	fi
}

gitdb_setup() {
	if [ -f /state/forge-token ]; then
		echo "gitdb is set up already"
		return
	fi
	if [ ! -f /state/gitdb-root-token ]; then
		GITDB_ADMIN_DSN="$PG/gitdb?sslmode=disable" gitdb-admin bootstrap --name root |
			awk 'NF { t = $0 } END { print t }' >/state/gitdb-root-token
	fi
	gitdb login --server http://hagane:8443 --token "$(cat /state/gitdb-root-token)"
	# Hagane's service account: it acts for Hagane's users, and creates orgs.
	again gitdb org create forge
	again gitdb service-account create forge hagane
	gitdb service-account act-as forge hagane on
	gitdb service-account site-admin forge hagane on
	# Hagane signs its users' git tokens; gitdb links each user to Hagane's id.
	again gitdb issuer add --oidc "$HAGANE_BASE_URL" --audience gitdb --user-tokens
	again gitdb org create acme
	gitdb grant add acme --principal forge/hagane --role admin
	psql -tAq "$PG/gitdb" -c "SELECT id FROM principals WHERE name = 'forge/hagane'" >/state/forge-id
	gitdb token create --for forge/hagane --expires 365d --description hagane-demo | jq -r .token >/state/forge-token.new
	mv /state/forge-token.new /state/forge-token
}

# embeddings: pulls HAGANE_EMBEDDING_MODEL into Ollama and registers it in
# the graph's database, so each graph build queues its embedding job.
# Registering a model twice is a no-op.
embeddings() {
	until curl -fsS -o /dev/null "$OLLAMA_URL/api/version"; do sleep 1; done
	echo "pulling $HAGANE_EMBEDDING_MODEL into Ollama"
	curl -fsS "$OLLAMA_URL/api/pull" -d "{\"model\": \"$HAGANE_EMBEDDING_MODEL\", \"stream\": false}" | jq -c .
	HAGANE_GRAPH_MIGRATE_DATABASE_URL="$PG/codeboard?sslmode=disable" hagane graph add-model --name "$HAGANE_EMBEDDING_MODEL"
}

case "${1:-}" in
db) db ;;
gitdb) gitdb_setup ;;
embeddings) embeddings ;;
*)
	echo "usage: setup.sh db | gitdb | embeddings" >&2
	exit 2
	;;
esac
