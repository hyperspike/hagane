<script setup lang="ts">
// Org settings › Imports › new: choose a connection, then repositories it
// can read. This plans the import; nothing is brought over until it is
// started, on the next page.
import { computed, reactive, ref, watch } from "vue";
import { useRouter } from "vue-router";
import { api } from "@/api/client";
import type { Visibility } from "@/api/types";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import LoadMore from "@/components/LoadMore.vue";
import { sizeText } from "@/lib/imports";
import { call, useLoad } from "@/lib/load";
import { failure } from "@/lib/mutate";
import { useOrg } from "@/lib/org";
import { usePaged } from "@/lib/paged";

const MOST = 500;
const { login, can } = useOrg();
const router = useRouter();
const conns = useLoad(login, () =>
  call(
    api.GET("/orgs/{org}/import-connections", {
      params: { path: { org: login.value } },
    }),
  ),
);
const conn = ref("");
watch(
  () => conns.data,
  (d) => (conn.value = d?.items.length === 1 ? d.items[0]!.id : ""),
);
const sources = usePaged(
  () => `${login.value}/${conn.value}`,
  (cursor) =>
    conn.value
      ? call(
          api.GET("/orgs/{org}/import-connections/{connection_id}/repos", {
            params: {
              path: { org: login.value, connection_id: conn.value },
              query: cursor ? { cursor } : {},
            },
          }),
        )
      : Promise.resolve({ items: [] }),
);
const filter = ref("");
const shown = computed(() =>
  sources.items.filter((s) =>
    s.source.toLowerCase().includes(filter.value.trim().toLowerCase()),
  ),
);
const chosen = reactive(
  new Map<string, { name: string; visibility: Visibility; epics: boolean }>(),
);
watch(conn, () => chosen.clear());
function toggle(source: string, name: string) {
  if (chosen.has(source)) chosen.delete(source);
  else chosen.set(source, { name, visibility: "private", epics: false });
}
// GitLab's epics are a group's: one chosen repo of each group may take them.
const gitlab = computed(
  () => conns.data?.items.find((c) => c.id === conn.value)?.kind === "gitlab",
);
const groupOf = (source: string) =>
  source.slice(0, Math.max(source.lastIndexOf("/"), 0));
function takeEpics(source: string, on: boolean) {
  for (const [other, c] of chosen)
    if (
      on &&
      other !== source &&
      groupOf(other).toLowerCase() === groupOf(source).toLowerCase()
    )
      c.epics = false;
  chosen.get(source)!.epics = on;
}

// All that match the filter, on the pages not read yet too.
const finding = ref(false);
async function chooseAll() {
  const from = `${login.value}/${conn.value}`;
  finding.value = true;
  try {
    while (sources.next && !sources.error && sources.items.length < 10000) {
      if (sources.loadingMore) await new Promise((r) => setTimeout(r, 100));
      else await sources.more();
      if (from !== `${login.value}/${conn.value}`) return;
    }
    if (sources.error) return;
    for (const s of shown.value)
      if (chosen.size < MOST && !chosen.has(s.source)) toggle(s.source, s.name);
  } finally {
    finding.value = false;
  }
}

const busy = ref(false);
const error = ref("");
async function plan() {
  busy.value = true;
  error.value = "";
  try {
    const i = await call(
      api.POST("/orgs/{org}/imports", {
        params: { path: { org: login.value } },
        body: {
          connection_id: conn.value,
          repos: [...chosen].map(([source, c]) => ({
            source,
            name: c.name.trim(),
            visibility: c.visibility,
            ...(c.epics ? { epics: true } : {}),
          })),
        },
      }),
    );
    await router.replace({
      name: "org-import",
      params: { org: login.value, id: i.id },
    });
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <div class="stack">
    <p class="back">
      <RouterLink
        :to="{ name: 'org-imports', params: { org: login } }"
        class="small"
        ><Icon name="arrow-left" :size="12" /> Imports</RouterLink
      >
    </p>
    <h2 class="h-section">Import repositories</h2>
    <ErrorState v-if="conns.error" :error="conns.error" />
    <Loading v-else-if="!conns.data" />
    <p v-else-if="!conns.data.items.length" class="box box-empty">
      {{ login }} has no connection to import through. An owner of your
      enterprise makes one, under Enterprise settings › Imports, and gives it to
      {{ login }}.
    </p>
    <form v-else class="stack" @submit.prevent="plan">
      <div class="field">
        <label for="oi-conn">From</label>
        <select id="oi-conn" v-model="conn" class="input" required>
          <option value="" disabled>Choose a connection…</option>
          <option v-for="c in conns.data.items" :key="c.id" :value="c.id">
            {{ c.name }} ({{ c.account }} on
            {{ c.host.replace("https://", "") }}){{
              c.problem ? " — not working" : ""
            }}
          </option>
        </select>
      </div>
      <section v-if="conn" class="box" aria-labelledby="oi-h">
        <header class="box-header top">
          <h3 id="oi-h" class="hh">Repositories</h3>
          <span class="counter">{{ chosen.size }}</span>
          <span class="spacer" />
          <button
            v-if="chosen.size"
            type="button"
            class="btn btn-small"
            :disabled="finding"
            @click="chosen.clear()"
          >
            Choose none
          </button>
          <button
            type="button"
            class="btn btn-small"
            :disabled="finding || sources.loading || chosen.size >= MOST"
            @click="chooseAll"
          >
            {{
              finding
                ? "Finding them all…"
                : filter.trim()
                  ? "Choose all that match"
                  : "Choose all"
            }}
          </button>
          <label for="oi-filter" class="sr-only">Filter those listed</label>
          <input
            id="oi-filter"
            v-model="filter"
            type="search"
            class="input narrow"
            placeholder="Filter those listed"
            autocomplete="off"
          />
        </header>
        <ErrorState v-if="sources.error" :error="sources.error" />
        <Loading v-else-if="sources.loading" />
        <p v-else-if="!sources.items.length" class="box-empty">
          The connection can read no repositories. If it is an App, it may not
          be installed yet.
        </p>
        <template v-else>
          <ul class="list">
            <li v-for="s in shown" :key="s.source" class="box-row">
              <label class="choice">
                <input
                  type="checkbox"
                  :checked="chosen.has(s.source)"
                  :disabled="!chosen.has(s.source) && chosen.size >= MOST"
                  @change="toggle(s.source, s.name)"
                />
                <span class="mono">{{ s.source }}</span>
                <span v-if="s.private" class="tag tag-outline">Private</span>
                <span v-if="s.archived" class="tag tag-outline">Archived</span>
                <span v-if="s.fork" class="tag tag-outline">Fork</span>
                <span class="small muted">{{ sizeText(s.size_kib) }}</span>
              </label>
              <div v-if="chosen.has(s.source)" class="as small">
                <label :for="`oi-n-${s.source}`">as {{ login }}/</label>
                <input
                  :id="`oi-n-${s.source}`"
                  v-model="chosen.get(s.source)!.name"
                  class="input mono narrow"
                  required
                  pattern="[A-Za-z0-9._\-]{1,100}"
                  autocomplete="off"
                  spellcheck="false"
                />
                <label :for="`oi-v-${s.source}`" class="sr-only"
                  >Visibility of {{ s.name }}</label
                >
                <select
                  :id="`oi-v-${s.source}`"
                  v-model="chosen.get(s.source)!.visibility"
                  class="input vis"
                >
                  <option value="private">Private</option>
                  <option value="internal">Internal</option>
                  <option value="public">Public</option>
                </select>
                <label v-if="gitlab" class="choice"
                  ><input
                    type="checkbox"
                    :checked="chosen.get(s.source)!.epics"
                    @change="
                      takeEpics(
                        s.source,
                        ($event.target as HTMLInputElement).checked,
                      )
                    "
                  />
                  Bring {{ groupOf(s.source) }}'s epics here</label
                >
              </div>
            </li>
            <li v-if="!shown.length" class="box-empty">
              None of those listed match.
            </li>
          </ul>
          <LoadMore
            v-if="sources.next"
            :loading="sources.loadingMore"
            @more="sources.more"
          />
        </template>
      </section>
      <div class="form-actions">
        <button
          type="submit"
          class="btn btn-primary"
          :disabled="busy || !chosen.size || !can('org.imports.write')"
        >
          {{ busy ? "Planning…" : "Plan the import" }}
        </button>
        <span class="small secondary">{{
          chosen.size >= MOST
            ? `At most ${MOST} at a time.`
            : "Nothing is brought over yet."
        }}</span>
      </div>
      <p v-if="error" class="text-danger back" role="alert">{{ error }}</p>
    </form>
  </div>
</template>

<style scoped>
.back {
  margin: 0;
}

.top,
.as {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: var(--space-2);
}

.as {
  margin: var(--space-2) 0 0 var(--space-5);
}

.hh {
  margin: 0;
  font-size: var(--font-size-base);
}

.box-row {
  display: block;
}

.narrow {
  max-width: 220px;
}

.vis {
  width: auto;
}

.choice {
  font-weight: normal;
  flex-wrap: wrap;
}

.list {
  list-style: none;
  margin: 0;
  padding: 0;
}
</style>
