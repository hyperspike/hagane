<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { api, call, q, ApiError, toApiError } from '@/api/client'
import type { ActionResult } from '@/api/types'
import { useAsync, qs } from '@/lib/useAsync'
import { useTitle } from '@/lib/title'
import { ts, first, fixed } from '@/lib/format'
import { afterAction } from '@/lib/flash'
import ErrorBanner from '@/components/ErrorBanner.vue'
import Loading from '@/components/Loading.vue'
import MemoryText from '@/components/MemoryText.vue'
import TrustBadge from '@/components/TrustBadge.vue'
import SourceLink from '@/components/SourceLink.vue'
import LineDiff from '@/components/LineDiff.vue'
import AttributionInfo from '@/components/AttributionInfo.vue'

const route = useRoute()
const router = useRouter()
const id = computed(() => String(route.params.id ?? ''))
const { data, error, loading, reload } = useAsync(() =>
  call(api.GET('/memories/{id}', { params: { path: { id: id.value }, query: q({ scope: qs(route.query.scope) }) } })),
)
useTitle(() => data.value?.memory.title ?? 'Memory')

const m = computed(() => data.value?.memory)
const from = computed(() => data.value?.from || qs(route.query.scope) || undefined)

// Form state, reset whenever a memory (or a new revision of it) loads.
const approve = reactive({ note: '', promote: false, consent: false, rationale: '' })
const reject = reactive({ note: '' })
const promote = reactive({ consent: false, rationale: '' })
const archive = reactive({ reason: '' })
const supersede = reactive({ title: '', kind: '', content: '', rationale: '', source_uri: '', reason: '' })
watch(m, (v) => {
  if (!v) return
  Object.assign(approve, { note: '', promote: false, consent: false, rationale: '' })
  reject.note = ''
  Object.assign(promote, { consent: false, rationale: '' })
  archive.reason = ''
  Object.assign(supersede, { title: v.title, kind: v.kind, content: v.content, rationale: v.rationale ?? '', source_uri: v.source?.text ?? '', reason: '' })
})

const busy = ref(false)
const actionError = ref<ApiError | null>(null)
async function act(fn: () => Promise<ActionResult>) {
  if (busy.value) return
  busy.value = true
  actionError.value = null
  try {
    const r = await fn()
    await afterAction(router, r, { ...(from.value ? { scope: from.value } : {}), reload })
  } catch (e) {
    actionError.value = e instanceof ApiError ? e : toApiError(e)
  } finally {
    busy.value = false
  }
}

const path = () => ({ path: { id: id.value } })
function doApprove() {
  const v = m.value
  if (!v) return
  act(() =>
    call(
      api.POST('/memories/{id}/approve', {
        params: path(),
        body: {
          revision: v.revision,
          state_version: v.state_version,
          ...(approve.note ? { note: approve.note } : {}),
          ...(data.value?.promote && approve.promote ? { promote: true, consent: approve.consent, promote_rationale: approve.rationale } : {}),
        },
      }),
    ),
  )
}
function doReject() {
  const v = m.value
  if (!v) return
  act(() => call(api.POST('/memories/{id}/reject', { params: path(), body: { revision: v.revision, state_version: v.state_version, note: reject.note } })))
}
function doPromote() {
  const v = m.value
  if (!v) return
  act(() => call(api.POST('/memories/{id}/promote', { params: path(), body: { revision: v.revision, consent: promote.consent, promote_rationale: promote.rationale } })))
}
function doArchive() {
  const v = m.value
  if (!v) return
  act(() => call(api.POST('/memories/{id}/archive', { params: path(), body: { state_version: v.state_version, ...(archive.reason ? { reason: archive.reason } : {}) } })))
}
function doSupersede() {
  const v = m.value
  if (!v) return
  act(() =>
    call(
      api.POST('/memories/{id}/supersede', {
        params: path(),
        body: {
          revision: v.revision,
          kind: supersede.kind,
          title: supersede.title,
          content: supersede.content,
          reason: supersede.reason,
          ...(supersede.rationale ? { rationale: supersede.rationale } : {}),
          ...(supersede.source_uri ? { source_uri: supersede.source_uri } : {}),
        },
      }),
    ),
  )
}
function doOverride(other: string) {
  const v = m.value
  if (!v) return
  act(() => call(api.POST('/memories/{id}/override', { params: path(), body: { revision: v.revision, overridden: other } })))
}

const approvalText = computed(() => {
  const v = m.value
  if (!v) return ''
  if (v.trust === 'approved') return v.reviewer_name ? `Approved by ${v.reviewer_name} on ${ts(v.reviewed_at)} (revision ${v.review_revision ?? v.revision})` : 'Approved'
  if (v.review_decision === 'rejected') return `Rejected by ${v.reviewer_name ?? 'a maintainer'} on ${ts(v.reviewed_at)}`
  return 'Not approved'
})
const blocked = computed(() => (data.value?.findings.length ?? 0) > 0)
</script>

<template>
  <h1>{{ m?.title ?? 'Memory' }}</h1>
  <Loading :loading="loading" />
  <ErrorBanner :error="error" />
  <template v-if="data && m">
    <p class="meta">
      <span class="badge kind">{{ m.kind }}</span> <TrustBadge :trust="m.trust" />
      <span v-if="m.inherited" class="badge inh">Inherited · read-only here</span>
      <span v-if="m.status === 'superseded'" class="badge warn">Superseded</span>
      <span v-if="m.status === 'archived'" class="badge warn">Archived</span>
      <span>owned by <code>{{ m.origin_scope }}</code></span>
      <span v-if="data.from">viewed from <RouterLink :to="`/s/${data.from}`"><code>{{ data.from }}</code></RouterLink></span>
    </p>
    <p v-if="m.trust === 'unverified' || m.trust === 'cited'" class="notice">This is a proposal that no maintainer has approved<template v-if="m.trust === 'cited'">. It has a source link, but nobody checked that the source exists or supports the claim</template>. It is not team policy.</p>
    <p v-if="m.inherited" class="hint">Inherited from <code>{{ m.origin_scope }}</code>. To change it, ask a maintainer of that scope; a lower scope can instead propose an override.</p>

    <section class="content" aria-label="Content"><MemoryText :nodes="m.content_tree" /></section>
    <template v-if="m.rationale_tree?.length || m.rationale">
      <h2>Rationale</h2>
      <section v-if="m.rationale_tree" class="content"><MemoryText :nodes="m.rationale_tree" /></section>
      <section v-else class="content plain">{{ m.rationale }}</section>
    </template>
    <p v-if="m.source?.text">Source: <SourceLink :link="m.source" /></p>
    <p v-if="data.imported_from" class="notice imported">
      Imported from
      <RouterLink :to="{ path: '/graph/node', query: { scope: m.origin_scope, repo: data.imported_from.repo, node: data.imported_from.path } }"><code>{{ data.imported_from.path }}</code></RouterLink>
      in <code>{{ data.imported_from.repo }}</code> at <code>{{ data.imported_from.commit.slice(0, 12) }}</code>.
      Edit the record in the repository, not this memory: the next import replaces edits made here.
      <template v-if="data.imported_from.pending_superseded_by">
        The record says it is superseded by <RouterLink :to="`/m/${data.imported_from.pending_superseded_by}`">another memory</RouterLink>; a maintainer can apply that from the review queue.
      </template>
    </p>

    <h2>Provenance</h2>
    <dl class="prov">
      <dt>Origin scope</dt><dd><code>{{ m.origin_scope }}</code></dd>
      <dt>Author</dt><dd>{{ m.created_by_name }}, {{ ts(m.created_at) }}</dd>
      <dt>Created via</dt><dd><AttributionInfo :attribution="m.created_via" /></dd>
      <dt>Last revised via</dt><dd><AttributionInfo :attribution="m.revised_via" /></dd>
      <dt>Current revision</dt><dd>{{ m.revision }} by {{ m.revised_by_name }}, {{ ts(m.updated_at) }}</dd>
      <dt>Approval</dt><dd>{{ approvalText }}</dd>
      <template v-if="m.promoted_from">
        <dt>Promoted from</dt>
        <dd><RouterLink v-if="data.promoted_from" :to="`/m/${data.promoted_from.id}`">{{ data.promoted_from.title }}</RouterLink><span v-else class="hint">a memory you cannot read</span></dd>
      </template>
    </dl>

    <template v-if="data.chain.length">
      <h2>Superseded by</h2>
      <ol><li v-for="c in data.chain" :key="c.id"><RouterLink :to="`/m/${c.id}`">{{ c.title }}</RouterLink> <span class="badge">{{ c.status }}</span> in <code>{{ c.origin_scope }}</code></li></ol>
    </template>

    <template v-if="data.overrides.length">
      <h2>Overrides</h2>
      <p v-if="m.override_status === 'approved'"><span class="badge trust-approved">Override in effect</span> In this scope and below, this memory takes precedence over:</p>
      <p v-else><span class="badge warn">Proposed override, not in effect</span> Until a maintainer approves this exact revision, both memories apply. It would take precedence over:</p>
      <ul><li v-for="o in data.overrides" :key="o.id"><RouterLink :to="`/m/${o.id}`">{{ o.title }}</RouterLink> from <code>{{ o.origin_scope }}</code></li></ul>
    </template>

    <ErrorBanner :error="actionError" />

    <template v-if="data.conflicts.length">
      <h2>Similar memories in other scopes</h2>
      <p class="hint">These look alike. Lower scopes win when memories conflict, but only through an approved override.</p>
      <ul>
        <li v-for="c in data.conflicts" :key="c.other.id">
          <div class="pair">
            <div><strong><RouterLink :to="`/m/${c.memory.id}`">{{ c.memory.title }}</RouterLink></strong> <code>{{ c.memory.origin_scope }}</code> <TrustBadge :trust="c.memory.trust" /><div class="content"><MemoryText :nodes="c.memory.excerpt" /></div></div>
            <div><strong><RouterLink :to="`/m/${c.other.id}`">{{ c.other.title }}</RouterLink></strong> <code>{{ c.other.origin_scope }}</code> <TrustBadge :trust="c.other.trust" /><div class="content"><MemoryText :nodes="c.other.excerpt" /></div></div>
          </div>
          <p class="meta">similarity {{ fixed(c.similarity) }}</p>
          <form v-if="c.can_mark" @submit.prevent="doOverride(c.other.id)">
            <button type="submit" :disabled="busy">Mark as overriding</button> <span class="hint">Creates a new revision awaiting approval; nothing is hidden until then.</span>
          </form>
        </li>
      </ul>
    </template>

    <section v-if="data.can_review" class="review" aria-labelledby="rev-h">
      <h2 id="rev-h">Maintainer review</h2>
      <p>You are reviewing <strong>revision {{ m.revision }}</strong> exactly as shown above.</p>
      <p v-if="data.findings.length" class="flash err" role="alert">Secret scan: possible credentials in <template v-for="f in data.findings" :key="f.field + f.rule">{{ f.field }} ({{ f.rule }}) </template>. Approval and promotion will be refused.</p>
      <p v-else class="hint">Secret scan: nothing credential-shaped found.</p>

      <template v-if="m.trust !== 'approved'">
        <form class="stack" @submit.prevent="doApprove">
          <label for="note">Note (optional)</label><input id="note" v-model="approve.note" maxlength="2000">
          <fieldset v-if="data.promote">
            <legend>Also promote</legend>
            <p class="hint">Promoting shares this snapshot with reviewers of <code>{{ data.promote.parent.path }}</code>. If accepted, <strong>every scope below it inherits the memory</strong>, and the original here is superseded. Lower scopes may still override it.</p>
            <label><input v-model="approve.promote" type="checkbox"> Approve and promote to <code>{{ data.promote.parent.name }}</code></label>
            <label><input v-model="approve.consent" type="checkbox"> I consent to sharing this snapshot (content, rationale, source and my name) with that scope's reviewers.</label>
            <p class="hint">{{ data.promote.dest_maintainer ? 'You are also a maintainer there, so this completes in one step.' : 'You are not a maintainer there, so this becomes a request in their queue.' }}</p>
            <label for="pr">Why it belongs there</label><input id="pr" v-model="approve.rationale" maxlength="2000">
          </fieldset>
          <button class="primary" type="submit" :disabled="blocked || busy">Approve revision {{ m.revision }}</button>
        </form>
        <form class="stack" @submit.prevent="doReject">
          <label for="rnote">Rejection note (required)</label><input id="rnote" v-model="reject.note" maxlength="2000" required>
          <button type="submit" :disabled="busy">Reject revision {{ m.revision }}</button>
        </form>
      </template>
      <form v-else-if="data.promote" class="stack" @submit.prevent="doPromote">
        <h3>Promote to {{ data.promote.parent.name }}</h3>
        <p class="hint">Shares this approved snapshot with reviewers of <code>{{ data.promote.parent.path }}</code>. If accepted, every scope below it inherits the memory and the original here is superseded.{{ data.promote.dest_maintainer ? ' You are a maintainer there too, so it completes in one step.' : ' It becomes a request in their queue.' }}</p>
        <label><input v-model="promote.consent" type="checkbox" required> I consent to sharing this snapshot with that scope's reviewers.</label>
        <label for="pr2">Why it belongs there</label><input id="pr2" v-model="promote.rationale" maxlength="2000">
        <button class="primary" type="submit" :disabled="blocked || busy">{{ data.promote.dest_maintainer ? 'Promote now' : 'Request promotion' }}</button>
      </form>

      <details>
        <summary>Archive or supersede</summary>
        <form class="stack" @submit.prevent="doArchive">
          <label for="areason">Reason</label><input id="areason" v-model="archive.reason" maxlength="2000">
          <button type="submit" :disabled="busy">Archive</button>
        </form>
        <form class="stack" @submit.prevent="doSupersede">
          <p class="hint">Creates a replacement memory in this scope. It starts unverified and enters the review queue; approval does not carry over.</p>
          <label for="st">Title</label><input id="st" v-model="supersede.title" maxlength="200" required>
          <label for="sk">Kind</label>
          <select id="sk" v-model="supersede.kind"><option v-for="k in data.kinds" :key="k" :value="k">{{ k }}</option></select>
          <label for="sc">Content</label><textarea id="sc" v-model="supersede.content" rows="8" required></textarea>
          <label for="sr">Rationale</label><textarea id="sr" v-model="supersede.rationale" rows="3"></textarea>
          <label for="ss">Source URI</label><input id="ss" v-model="supersede.source_uri">
          <label for="sreason">Reason</label><input id="sreason" v-model="supersede.reason" maxlength="2000" required>
          <button type="submit" :disabled="busy">Supersede</button>
        </form>
      </details>
    </section>

    <h2>History</h2>
    <details v-for="r in data.revisions" :key="r.revision" class="rev">
      <summary>Revision {{ r.revision }} · {{ r.author }} · {{ ts(r.created_at) }}<template v-if="r.change_note"> · {{ first(r.change_note, 80) }}</template><template v-if="r.fields.length"> · changed: {{ r.fields.join(', ') }}</template></summary>
      <div class="meta">Saved via <AttributionInfo :attribution="r.attribution" /></div>
      <LineDiff v-if="r.diff.length" :lines="r.diff" />
      <p v-else-if="r.diff_note">{{ r.diff_note }}</p>
      <p v-else-if="r.revision > 1">Content unchanged.</p>
    </details>
    <h2>Lifecycle</h2>
    <ol class="events"><li v-for="(e, i) in data.events" :key="i">{{ ts(e.created_at) }} · <strong>{{ e.label }}</strong> (revision {{ e.revision }}) by {{ e.actor }}</li></ol>
  </template>
</template>
