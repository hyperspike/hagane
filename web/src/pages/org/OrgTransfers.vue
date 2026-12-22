<script setup lang="ts">
// Org settings › Transfers: repositories other orgs of the enterprise have
// offered this one (listOrgTransfers), to accept, giving the org's teams a
// role on them, or reject. A repository can't be pushed to while it's
// offered, and an offer lapses when it expires.
import { computed, reactive, ref } from "vue";
import { useRouter } from "vue-router";
import { api } from "@/api/client";
import type { Transfer } from "@/api/types";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { ownerLink, repoLink } from "@/lib/links";
import { call, useLoad } from "@/lib/load";
import { failure } from "@/lib/mutate";
import { useOrg } from "@/lib/org";
import { useRoleNames } from "@/lib/roles";

const { login, can } = useOrg();
const router = useRouter();
const offers = useLoad(login, () => call(api.GET("/orgs/{org}/transfers", { params: { path: { org: login.value }, query: { limit: 100 } } })));
// Decided here: gone from the list without a reload.
const decided = ref(new Set<string>());
const pending = computed(() => (offers.data?.items ?? []).filter((t) => t.state === "pending" && !decided.value.has(t.id)));

// The accept form, one offer at a time: teams to give a role on the repo.
const accepting = ref("");
const teamRoles = reactive<{ team: string; role: string }[]>([]);
const canTeams = computed(() => can("org.teams.read"));
const teams = useLoad(
  () => [login.value, accepting.value],
  () =>
    accepting.value && canTeams.value
      ? call(api.GET("/orgs/{org}/teams", { params: { path: { org: login.value }, query: { limit: 100 } } }))
      : Promise.resolve(undefined),
);
const repoRoles = useRoleNames("repo");
const freeTeams = computed(() => (teams.data?.items ?? []).filter((t) => !teamRoles.some((r) => r.team === t.slug)));
const addTeam = ref("");
const addRole = ref("write");

function openAccept(t: Transfer) {
  accepting.value = t.id;
  rejecting.value = "";
  teamRoles.splice(0);
  addTeam.value = "";
  addRole.value = "write";
  error.value = "";
}
function pushTeam() {
  if (!addTeam.value) return;
  teamRoles.push({ team: addTeam.value, role: addRole.value });
  addTeam.value = "";
}

const busy = ref("");
const error = ref("");
const done = ref<{ kind: "accepted" | "rejected"; transfer: Transfer }>();

async function accept(t: Transfer) {
  busy.value = t.id;
  error.value = "";
  try {
    const r = await call(
      api.POST("/orgs/{org}/transfers/{transfer_id}/accept", {
        params: { path: { org: login.value, transfer_id: t.id } },
        body: teamRoles.length ? { teams: teamRoles.map((x) => ({ ...x })) } : {},
      }),
    );
    decided.value = new Set([...decided.value, t.id]);
    accepting.value = "";
    done.value = { kind: "accepted", transfer: r };
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = "";
  }
}

const rejecting = ref("");
async function reject(t: Transfer) {
  busy.value = t.id;
  error.value = "";
  // 204: no body, so call() would refuse it.
  const r = await api.POST("/orgs/{org}/transfers/{transfer_id}/reject", { params: { path: { org: login.value, transfer_id: t.id } } });
  busy.value = "";
  if (r.response.ok) {
    decided.value = new Set([...decided.value, t.id]);
    rejecting.value = "";
    done.value = { kind: "rejected", transfer: t };
  } else error.value = failure(await call(Promise.resolve(r)).catch((e: unknown) => e));
}
const openRepo = (t: Transfer) => void router.push(repoLink({ owner: t.to.login, repo: t.name }));
</script>

<template>
  <div class="stack">
    <header>
      <h2 class="h-section">Transfers</h2>
      <p class="muted small intro">
        Repositories other organizations of the enterprise have offered {{ login }}. Accepting one makes it {{ login }}'s at once; its teams' roles stay
        behind, so give your own teams a role as you accept. No one can push to an offered repository until it's decided.
      </p>
    </header>

    <p v-if="done" class="box box-row notice small" role="status">
      <template v-if="done.kind === 'accepted'">
        <Icon name="check" />
        <span>
          <strong>{{ done.transfer.to.login }}/{{ done.transfer.name }}</strong> is now {{ login }}'s.
          <a href="#" @click.prevent="openRepo(done.transfer)">Open it</a>
        </span>
      </template>
      <template v-else>
        <Icon name="x" />
        <span>
          Rejected <strong>{{ done.transfer.name }}</strong>; it stays with
          <RouterLink :to="ownerLink(done.transfer.from.login)">{{ done.transfer.from.login }}</RouterLink>.
        </span>
      </template>
    </p>

    <ErrorState v-if="offers.error" :error="offers.error" />
    <Loading v-else-if="offers.loading && !offers.data" />
    <section v-else class="box" aria-labelledby="transfers-h">
      <header class="box-header">
        <h3 id="transfers-h" class="h">Offered to {{ login }}</h3>
        <span class="counter">{{ pending.length }}</span>
      </header>
      <p v-if="!pending.length" class="box-empty">No repositories are waiting for {{ login }} to accept them.</p>
      <ul v-else class="list">
        <li v-for="t in pending" :key="t.id" class="box-row offer">
          <div class="head">
            <Icon name="repo" class="muted" />
            <div class="what">
              <div>
                <RouterLink :to="ownerLink(t.from.login)" class="muted">{{ t.from.login }}</RouterLink>
                <span class="muted"> / </span>
                <strong>{{ t.name }}</strong>
                <Icon name="chevron-right" :size="12" class="muted arrow" />
                <span>{{ login }}/{{ t.name }}</span>
              </div>
              <div class="muted small">
                Offered <RelTime :at="t.created_at" />, lapses <RelTime :at="t.expires_at" />
              </div>
            </div>
            <span class="spacer" />
            <template v-if="accepting !== t.id && rejecting !== t.id">
              <button type="button" class="btn btn-small" :disabled="!!busy" @click="rejecting = t.id">Reject</button>
              <button type="button" class="btn btn-small btn-primary" :disabled="!!busy" @click="openAccept(t)">Accept…</button>
            </template>
          </div>

          <div v-if="rejecting === t.id" class="panel" role="group" :aria-label="`Reject ${t.name}`">
            <span class="small">Reject {{ t.name }}? It goes back to {{ t.from.login }}, which can push to it again.</span>
            <span class="spacer" />
            <button type="button" class="btn btn-small" :disabled="!!busy" @click="rejecting = ''">Keep it</button>
            <button type="button" class="btn btn-small btn-danger" :disabled="!!busy" @click="reject(t)">Reject</button>
          </div>

          <form v-if="accepting === t.id" class="panel accept" @submit.prevent="accept(t)">
            <div class="small strong">Give your teams a role on {{ t.name }}</div>
            <p v-if="!canTeams" class="muted small">You can't see {{ login }}'s teams; give them roles from the repository's settings afterwards.</p>
            <template v-else>
              <ul v-if="teamRoles.length" class="team-roles">
                <li v-for="(r, i) in teamRoles" :key="r.team" class="team-role small">
                  <Icon name="people" :size="12" class="muted" />
                  <span class="strong">{{ r.team }}</span>
                  <label :for="`tr-${t.id}-${i}`" class="sr-only">Role of {{ r.team }}</label>
                  <select :id="`tr-${t.id}-${i}`" v-model="r.role" class="input input-small">
                    <option v-for="x in repoRoles" :key="x" :value="x">{{ x }}</option>
                  </select>
                  <button type="button" class="btn btn-small" :aria-label="`Don't give ${r.team} a role`" @click="teamRoles.splice(i, 1)"><Icon name="x" /></button>
                </li>
              </ul>
              <div class="add small">
                <label :for="`at-${t.id}`" class="sr-only">Team</label>
                <select :id="`at-${t.id}`" v-model="addTeam" class="input input-small" :disabled="teams.loading">
                  <option value="">{{ teams.loading ? "Loading teams…" : freeTeams.length ? "Add a team…" : "No more teams" }}</option>
                  <option v-for="x in freeTeams" :key="x.slug" :value="x.slug">{{ x.name || x.slug }}</option>
                </select>
                <label :for="`ar-${t.id}`" class="sr-only">Role</label>
                <select :id="`ar-${t.id}`" v-model="addRole" class="input input-small">
                  <option v-for="x in repoRoles" :key="x" :value="x">{{ x }}</option>
                </select>
                <button type="button" class="btn btn-small" :disabled="!addTeam" @click="pushTeam">Add</button>
              </div>
            </template>
            <div class="actions">
              <span v-if="!teamRoles.length" class="muted small">With no teams, only org owners and members' own grants reach it.</span>
              <span class="spacer" />
              <button type="button" class="btn btn-small" :disabled="!!busy" @click="accepting = ''">Cancel</button>
              <button type="submit" class="btn btn-small btn-primary" :disabled="!!busy">{{ busy === t.id ? "Accepting…" : `Accept ${t.name}` }}</button>
            </div>
          </form>
          <p v-if="error && (accepting === t.id || rejecting === t.id)" class="text-danger small err" role="alert">{{ error }}</p>
        </li>
      </ul>
    </section>
  </div>
</template>

<style scoped>
.h {
  margin: 0;
  font-size: var(--font-size-base);
}

.intro {
  margin: var(--space-1) 0 0;
}

.notice {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  margin: 0;
}

.list,
.team-roles {
  list-style: none;
  margin: 0;
  padding: 0;
}

.offer {
  display: flex;
  flex-direction: column;
  align-items: stretch;
  gap: var(--space-3);
}

.head {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: var(--space-2);
}

.what {
  min-width: 0;
  overflow-wrap: anywhere;
}

.arrow {
  margin: 0 4px;
}

.panel {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: var(--space-2);
  padding: var(--space-3);
  border-radius: var(--radius-default);
  background: var(--color-surface-inset);
}

.accept {
  flex-direction: column;
  align-items: stretch;
}

.team-roles {
  display: flex;
  flex-direction: column;
  gap: var(--space-1);
}

.team-role,
.add,
.actions {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: var(--space-2);
}

.input-small {
  height: var(--control-height-small);
  padding: 0 6px;
}

.strong {
  font-weight: var(--font-weight-semibold);
}

.err {
  margin: 0;
}
</style>
