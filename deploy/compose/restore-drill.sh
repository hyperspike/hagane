#!/usr/bin/env bash
# The restore drill (docs/design/backup-restore.md §8; make restore-drill):
# on a stack of its own (the demo's, with docker-compose.drill.yml), it
#   1. writes probes: an issue with an attachment, an LFS file, a bot
#      with a token, a push, and waits for main's code graph;
#   2. waits for a restorable cut;
#   3. writes more: a second issue, a second LFS file, the bot's token
#      revoked, dave removed from acme, a push to a new branch and its
#      graph, and counts the signals since the cut;
#   4. kills Hagane, saves the tail, restores Postgres (every database:
#      they share one cluster here) to the cut from a base backup and the
#      WAL archive, resyncs gitdb, reconciles, and starts Hagane;
#   5. checks that the first probes are there, the attachment's and LFS
#      file's bytes too, main's graph at main, and the second issue, LFS
#      file and branch's graph aren't (the second LFS file's blob waits as
#      garbage), that the signals since the cut are back, and that the
#      base backup is listed,
#      that the next issue's number isn't the second's, that the revoked
#      token and the removed member stay so, that the audit chain verifies
#      through the restore record, and that gitdb-admin check --full is
#      clean;
# and prints the RPO (the cut to the kill) and the RTO (the kill to the
# first API and git requests served). KEEP=1 leaves the stack up; it's dropped otherwise.
set -euo pipefail
shopt -s inherit_errexit # a failure inside $(...) stops the drill too
cd "$(dirname "$0")"

export HAGANE_DEMO_PORT=${HAGANE_DRILL_PORT:-8095} HAGANE_DEMO_KEYCLOAK_PORT=${HAGANE_DRILL_KEYCLOAK_PORT:-8185} \
	HAGANE_DEMO_SSH_PORT=${HAGANE_DRILL_SSH_PORT:-2227} HAGANE_DEMO_PG_PORT=${HAGANE_DRILL_PG_PORT:-55449}
dc() { docker compose -p hagane-drill -f docker-compose.yml -f docker-compose.drill.yml "$@"; }
API=http://127.0.0.1:$HAGANE_DEMO_PORT/api/v1
SERVICES=(postgres valkey setup-db gitdb-node hagane door keycloak gitdb-router setup-gitdb seed)
PGDATA=/var/lib/postgresql/18/docker
GITDB_DSN=postgres://postgres:dev@postgres:5432/gitdb?sslmode=disable

say() { printf '\n== %s\n' "$*"; }
fail() { printf 'DRILL FAILED: %s\n' "$*" >&2; exit 1; }
cleanup() {
	if [ "${KEEP:-}" != 1 ]; then
		dc down -v --remove-orphans >/dev/null 2>&1 || true
	fi
}
trap cleanup EXIT

# api <method> <path> [token] [body]: the response body; fails on an error.
api() {
	curl -fsS -X "$1" -H "Authorization: Bearer ${3:-tok-alice}" -H 'Content-Type: application/json' \
		${4:+-d "$4"} "$API$2"
}
# status <method> <path> [token]: the HTTP status alone.
status() {
	curl -s -o /dev/null -w '%{http_code}' -X "$1" -H "Authorization: Bearer ${3:-tok-alice}" "$API$2"
}
sql() { dc exec -T postgres psql -U postgres -d "$1" -tAq -c "$2"; }
# lfs <operation> <oid> <size>: the batch API's answer for one object.
lfs() {
	curl -fsS -u "x:tok-alice" -H 'Accept: application/vnd.git-lfs+json' -H 'Content-Type: application/vnd.git-lfs+json' \
		-d "{\"operation\":\"$1\",\"transfers\":[\"basic\"],\"objects\":[{\"oid\":\"$2\",\"size\":$3}]}" \
		"http://127.0.0.1:$HAGANE_DEMO_PORT/acme/widgets.git/info/lfs/objects/batch"
}
# lfs_put <text>: uploads text to acme/widgets' LFS, as git-lfs would, and
# prints its oid.
lfs_put() {
	local oid size a href
	oid=$(printf %s "$1" | shasum -a 256 | cut -d' ' -f1) size=${#1}
	a=$(lfs upload "$oid" "$size" | jq -c '.objects[0].actions // {}')
	href=$(echo "$a" | jq -r '.upload.href // empty')
	[ -n "$href" ] || fail "LFS gave no upload for $oid: $a"
	# The action's own headers, and alice's token, as git-lfs sends them
	# unless the action is authenticated.
	local -a hdr=(-u "x:tok-alice")
	while IFS= read -r h; do
		[ -n "$h" ] && hdr+=(-H "$h")
	done < <(echo "$a" | jq -r '.upload.header // {} | to_entries[] | "\(.key): \(.value)"')
	printf %s "$1" | curl -fsS -X PUT "${hdr[@]}" --data-binary @- "$href" >/dev/null
	href=$(echo "$a" | jq -r '.verify.href // empty')
	if [ -n "$href" ]; then
		curl -fsS -u "x:tok-alice" -H 'Content-Type: application/vnd.git-lfs+json' -d "{\"oid\":\"$oid\",\"size\":$size}" "$href" >/dev/null
	fi
	echo "$oid"
}
# lfs_get <oid> <size>: the object's bytes, or nothing when the batch says
# it isn't there.
lfs_get() {
	local href
	href=$(lfs download "$1" "$2" | jq -r '.objects[0].actions.download.href // empty')
	[ -z "$href" ] || curl -fsS -u "x:tok-alice" "$href"
}
# graph_head <ref>: the commit acme/widgets' graph of a branch is at, if it has one.
graph_head() {
	sql codeboard "SELECT coalesce(head_commit, 'none') FROM code_graphs WHERE repo_id = '33333333-3333-4333-8333-333333333333' AND ref = '$1'"
}
now() { date +%s; }

# All in a function, so bash reads the whole script before it runs any.
main() {
	say "starting a stack of its own (hagane-drill)"
	dc down -v --remove-orphans >/dev/null 2>&1 || true
	dc build hagane
	dc run --rm --no-deps -u root --entrypoint sh postgres -c 'mkdir -p /archive/wal && chown -R postgres:postgres /archive'
	dc up -d "${SERVICES[@]}"
	until [ "$(dc ps -a seed --format '{{.State}}')" = exited ]; do sleep 2; done
	[ "$(dc ps -a seed --format '{{.ExitCode}}')" = 0 ] || fail "the seed failed: $(dc logs seed | tail -20)"
	until [ "$(status GET /repos/acme/widgets)" = 200 ]; do sleep 2; done
	say "a base backup, before anything the drill writes"
	# pg_basebackup can't: it sends the files as tar, and pgGraph's names
	# are too long for tar. So the low-level API, as WAL-G and pgBackRest
	# use it: start, copy the files, stop, and keep its label.
	dc exec -T -u postgres postgres sh -c "psql -v ON_ERROR_STOP=1 -tAq <<'SQL'
SELECT pg_backup_start('drill', true);
\\! cp -a $PGDATA /archive/base 2>/dev/null; rm -rf /archive/base/pg_wal/* /archive/base/postmaster.pid
\\o /archive/base/backup_label
SELECT labelfile FROM pg_backup_stop(true);
SQL"
	dc exec -T postgres test -s /archive/base/backup_label -a -f /archive/base/PG_VERSION || fail "no base backup"

	say "1. the first probes"
	att=$(curl -fsS -X POST -H 'Authorization: Bearer tok-alice' -H 'Content-Type: application/octet-stream' \
		--data-binary 'restore drill' "$API/repos/acme/widgets/attachments?name=drill.txt" | jq -r .id)
	issue1=$(api POST /repos/acme/widgets/issues tok-alice \
		"{\"title\":\"Restore drill: before the cut\",\"body\":\"[drill.txt](/attachments/$att)\"}" | jq -r .number)
	api POST /orgs/acme/bots tok-alice '{"login":"drill-bot"}' >/dev/null
	tok=$(api POST /orgs/acme/bots/drill-bot/tokens tok-alice '{"name":"drill"}')
	bot_token=$(echo "$tok" | jq -r .token) bot_token_id=$(echo "$tok" | jq -r .id)
	[ "$(status GET /orgs/acme "$bot_token")" = 200 ] || fail "the bot's token doesn't work"
	[ "$(status GET /orgs/acme/members/dave)" = 200 ] || fail "dave isn't in acme"
	gt=$(api POST /user/git-tokens tok-alice '{}')
	git_url="http://$(echo "$gt" | jq -r .username):$(echo "$gt" | jq -r .token)@127.0.0.1:$HAGANE_DEMO_PORT/acme/widgets.git"
	main_before=$(git ls-remote "$git_url" refs/heads/main | cut -f1)
	[ -n "$main_before" ] || fail "acme/widgets has no main"
	lfs1="restore drill: an LFS file from before the cut"
	oid1=$(lfs_put "$lfs1")
	[ "$(lfs_get "$oid1" ${#lfs1})" = "$lfs1" ] || fail "the first LFS file doesn't read back"
	for _ in $(seq 1 60); do
		[ "$(graph_head main)" = "$main_before" ] && break
		sleep 2
	done
	[ "$(graph_head main)" = "$main_before" ] || fail "main has no code graph at $main_before"
	written=$(date -u +%Y-%m-%dT%H:%M:%SZ)

	say "2. waiting for a restorable cut made after them"
	cut=""
	for _ in $(seq 1 60); do
		cut=$(sql hagane "SELECT name FROM backup_cuts WHERE restorable_at IS NOT NULL AND created_at > '$written' ORDER BY slot LIMIT 1")
		[ -n "$cut" ] && break
		sleep 5
	done
	[ -n "$cut" ] || fail "no restorable cut within 5 minutes: $(dc exec -T hagane sh -c 'export HAGANE_GITDB_FORGE_ID=$(cat /state/forge-id) HAGANE_GITDB_TOKEN=$(cat /state/forge-token)
		hagane backup status' 2>&1 || true)"
	cut_at=$(sql hagane "SELECT extract(epoch FROM created_at)::bigint FROM backup_cuts WHERE name = '$cut'")
	echo "cut $cut"

	say "3. what comes after the cut"
	issue2=$(api POST /repos/acme/widgets/issues tok-alice '{"title":"Restore drill: after the cut"}' | jq -r .number)
	api DELETE "/orgs/acme/bots/drill-bot/tokens/$bot_token_id" >/dev/null
	[ "$(status GET /orgs/acme "$bot_token")" = 401 ] || fail "the revoked token still works"
	[ "$(status DELETE /orgs/acme/members/dave)" = 204 ] || fail "dave wasn't removed"
	w=$(mktemp -d)
	git -C "$w" init -q
	git -C "$w" fetch -q "$git_url" main
	git -C "$w" checkout -q FETCH_HEAD
	git -C "$w" -c user.name=Alice -c user.email=alice@acme.example commit -q --allow-empty -m "Restore drill: after the cut"
	git -C "$w" push -q "$git_url" HEAD:refs/heads/drill
	drill_head=$(git -C "$w" rev-parse HEAD)
	rm -rf "$w"
	lfs2="restore drill: an LFS file from after the cut"
	oid2=$(lfs_put "$lfs2")
	key2=$(sql hagane "SELECT blob_key FROM lfs_objects WHERE oid = '$oid2'")
	[ -n "$key2" ] || fail "the second LFS file has no blob"
	for _ in $(seq 1 60); do
		[ "$(graph_head drill)" = "$drill_head" ] && break
		sleep 2
	done
	[ "$(graph_head drill)" = "$drill_head" ] || fail "the drill branch has no code graph"
	sleep 12 # past archive_timeout, as a real loss would be some time after

	say "4. the loss, and the restore"
	dc exec -T hagane sh -c 'touch /drill/hold; pkill -KILL -f "hagane serve"'
	killed=$(now)
	signals_after=$(sql hagane_signals "SELECT count(*) FROM signals WHERE recorded_at > to_timestamp($cut_at)")
	[ "$signals_after" -gt 0 ] || fail "no signal was recorded after the cut"
	rpo=$((killed - cut_at))
	dc exec -T hagane sh -c 'export HAGANE_GITDB_FORGE_ID=$(cat /state/forge-id) HAGANE_GITDB_TOKEN=$(cat /state/forge-token)
		hagane restore save-tail --cut '"$cut"' --out /drill/tail.json'
	dc stop -t 5 gitdb-router gitdb-node >/dev/null
	dc stop -t 30 postgres >/dev/null
	dc run --rm --no-deps -u root --entrypoint sh postgres -c "set -e
		rm -rf $PGDATA.lost && mv $PGDATA $PGDATA.lost
		cp -a /archive/base $PGDATA && chown -R postgres:postgres $PGDATA && chmod 700 $PGDATA
		touch $PGDATA/recovery.signal
		printf \"restore_command = 'cp /archive/wal/%%f %%p'\nrecovery_target_name = '$cut'\nrecovery_target_action = 'promote'\n\" >> $PGDATA/postgresql.auto.conf"
	dc up -d --wait postgres
	until [ "$(sql postgres 'SELECT pg_is_in_recovery()')" = f ]; do sleep 1; done
	sql postgres "ALTER SYSTEM RESET restore_command" >/dev/null
	sql postgres "ALTER SYSTEM RESET recovery_target_name" >/dev/null
	sql postgres "ALTER SYSTEM RESET recovery_target_action" >/dev/null
	dc up -d --wait gitdb-node
	dc exec -T -e GITDB_ADMIN_DSN="$GITDB_DSN" gitdb-node gitdb-admin pitr-resync
	dc up -d --wait gitdb-router
	dc exec -T hagane sh -c 'export HAGANE_GITDB_FORGE_ID=$(cat /state/forge-id) HAGANE_GITDB_TOKEN=$(cat /state/forge-token)
		hagane restore reconcile --cut '"$cut"' --tail /drill/tail.json'
	dc exec -T hagane rm /drill/hold
	until [ "$(status GET /repos/acme/widgets)" = 200 ]; do sleep 0.5; done
	# Served means git too: gitdb's router reaches the new server's authz.
	gt=$(api POST /user/git-tokens tok-alice '{}')
	git_url="http://$(echo "$gt" | jq -r .username):$(echo "$gt" | jq -r .token)@127.0.0.1:$HAGANE_DEMO_PORT/acme/widgets.git"
	until git ls-remote "$git_url" refs/heads/main >/dev/null 2>&1; do sleep 0.5; done
	rto=$(($(now) - killed))

	say "5. checks"
	[ "$(lfs_get "$oid1" ${#lfs1})" = "$lfs1" ] || fail "the LFS file from before the cut is gone"
	[ -z "$(lfs_get "$oid2" ${#lfs2})" ] || fail "the LFS file from after the cut is back"
	[ "$(sql hagane "SELECT count(*) FROM blob_garbage WHERE key = '$key2'")" = 1 ] ||
		fail "the blob of the LFS file from after the cut isn't queued as garbage"
	[ "$(graph_head main)" = "$main_before" ] || fail "main's code graph isn't at main: $(graph_head main)"
	[ -z "$(graph_head drill)" ] || fail "the drill branch's code graph is back"
	n=$(sql hagane_signals "SELECT count(*) FROM signals WHERE recorded_at > to_timestamp($cut_at)")
	[ "$n" -ge "$signals_after" ] || fail "$n signals since the cut, of $signals_after"
	st=$(dc exec -T hagane sh -c 'export HAGANE_GITDB_FORGE_ID=$(cat /state/forge-id) HAGANE_GITDB_TOKEN=$(cat /state/forge-token)
		hagane backup status' 2>&1) || true
	echo "$st" | grep -Eq '^hagane +[1-9][0-9]* ' || fail "backup status lists no base backup of hagane: $st"
	[ "$(status GET "/repos/acme/widgets/issues/$issue1")" = 200 ] || fail "issue #$issue1, from before the cut, is gone"
	[ "$(curl -fsS -H 'Authorization: Bearer tok-alice' "$API/repos/acme/widgets/attachments/$att")" = "restore drill" ] ||
		fail "the attachment's bytes are gone"
	[ "$(status GET "/repos/acme/widgets/issues/$issue2")" = 404 ] || fail "issue #$issue2, from after the cut, is back"
	issue3=$(api POST /repos/acme/widgets/issues tok-alice '{"title":"Restore drill: after the restore"}' | jq -r .number)
	[ "$issue3" -gt "$issue2" ] || fail "the next issue is #$issue3: #$issue2 was handed out after the cut"
	[ "$(status GET /orgs/acme "$bot_token")" = 401 ] || fail "the token revoked after the cut works again"
	[ "$(status GET /orgs/acme/members/dave)" = 404 ] || fail "dave, removed after the cut, is a member again"
	v=$(api GET /enterprises/acme/audit-log/verify)
	[ "$(echo "$v" | jq -r .verified)" = true ] || fail "the audit chain is broken: $v"
	[ "$(sql hagane "SELECT count(*) FROM audit_log WHERE event = 'system.restore'")" -ge 1 ] || fail "no system.restore record"
	[ "$(git ls-remote "$git_url" refs/heads/main | cut -f1)" = "$main_before" ] || fail "main isn't where it was at the cut"
	[ -z "$(git ls-remote "$git_url" refs/heads/drill)" ] || fail "the branch pushed after the cut is back"
	dc exec -T -e GITDB_ADMIN_DSN="$GITDB_DSN" gitdb-node gitdb-admin check --full || fail "gitdb-admin check --full isn't clean"

	say "the drill passed"
	printf 'RPO %ds (the cut to the loss)\nRTO %ds (the loss to the first API and git requests served)\n' "$rpo" "$rto"
}
main "$@"
