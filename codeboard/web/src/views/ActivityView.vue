<script setup lang="ts">
import { computed, onMounted, onUnmounted, shallowRef } from 'vue'
import { ApiError, toApiError } from '@/api/client'
import { session } from '@/api/session'
import { activity, startActivity, loadOlder, markSeen, deliveryStatus } from '@/lib/activity'
import { useTitle } from '@/lib/title'
import { ago, ts } from '@/lib/format'
import ErrorBanner from '@/components/ErrorBanner.vue'
import Loading from '@/components/Loading.vue'

useTitle(() => 'Activity')
const error = shallowRef<ApiError | null>(null)
const loading = shallowRef(false)

async function connect(): Promise<void> {
  loading.value = true
  error.value = null
  try {
    await startActivity()
  } catch (e) {
    error.value = e instanceof ApiError ? e : toApiError(e)
  } finally {
    loading.value = false
  }
}

async function older(): Promise<void> {
  try {
    await loadOlder()
  } catch (e) {
    error.value = e instanceof ApiError ? e : toApiError(e)
  }
}

onMounted(() => {
  markSeen()
  void connect()
})
// Leaving the page keeps the stream, so the navigation can count new
// deliveries; looking again clears the count.
onUnmounted(markSeen)

const live = computed(() => activity.state === 'live')
const stateText = computed(() => {
  switch (activity.state) {
    case 'live': return 'Live'
    case 'connecting': return 'Connecting…'
    case 'paused': return 'Paused'
    case 'ended': return 'Signed out'
    default: return 'Not connected'
  }
})
const toText: Record<string, string> = { agent: 'the agent', session: 'one session', principal: 'you (all your agents present)', scope: 'everyone in the scope' }
const statusText: Record<string, string> = { acknowledged: 'Acknowledged', expired: 'Expired unread', waiting: 'Waiting' }
const bearer = computed(() => session.info?.auth_method === 'bearer')
</script>

<template>
  <h1>Activity</h1>
  <p class="activity-state" role="status">
    <span class="live-dot" :class="{ on: live }" aria-hidden="true"></span>
    {{ stateText }}<template v-if="activity.reason"> · {{ activity.reason }}</template>
    <button v-if="activity.state === 'paused' || activity.state === 'idle'" type="button" class="link-button" @click="connect">Reconnect</button>
  </p>
  <p v-if="bearer" class="notice">Signal delivery status needs a signed-in browser session; a token cannot read it.</p>
  <Loading :loading="loading" />
  <ErrorBanner :error="error" />

  <h2>Your agents</h2>
  <p class="hint">An agent is one worktree on one machine, or one CI pipeline. Names, repositories and branches are set by your clients.</p>
  <table v-if="activity.agents.length" class="activity-agents">
    <thead><tr><th scope="col">Agent</th><th scope="col">Repository</th><th scope="col">Branch</th><th scope="col">Live sessions</th><th scope="col">Last seen</th></tr></thead>
    <tbody>
      <tr v-for="a in activity.agents" :key="a.id">
        <td><code>{{ a.handle }}</code><span v-if="a.ephemeral" class="badge">ephemeral</span></td>
        <td>{{ a.repo }}</td>
        <td>{{ a.branch }}</td>
        <td>{{ a.live_sessions }}</td>
        <td :title="ts(a.last_seen_at)">{{ ago(a.last_seen_at) }}</td>
      </tr>
    </tbody>
  </table>
  <p v-else-if="!loading" class="empty">You have no agents yet. Start <code>codeboard client run</code> in a repository to register one.</p>

  <h2>Signals to your agents</h2>
  <p class="hint">Who signalled which of your agents, and whether the agent has read it. What a signal says stays in that agent's inbox: only the agent and its sender can read it.</p>
  <table v-if="activity.deliveries.length" class="activity-signals">
    <thead><tr><th scope="col">Delivered</th><th scope="col">To</th><th scope="col">From</th><th scope="col">Scope</th><th scope="col">Addressed to</th><th scope="col">Status</th></tr></thead>
    <tbody>
      <tr v-for="d in activity.deliveries" :key="d.signal_id + '/' + d.agent_id">
        <td :title="ts(d.delivered_at)">{{ ago(d.delivered_at) }}</td>
        <td><code>{{ d.agent }}</code></td>
        <td>{{ d.from.name }}<template v-if="d.from.agent"> · <code>{{ d.from.agent }}</code></template><template v-else-if="d.from.person"> ({{ d.from.person }})</template></td>
        <td><RouterLink :to="'/s/' + d.scope">{{ d.scope }}</RouterLink></td>
        <td>{{ d.to_session ? toText.session : (toText[d.to_kind] ?? d.to_kind) }}</td>
        <td>
          <span class="badge" :class="{ 'trust-approved': deliveryStatus(d) === 'acknowledged', warn: deliveryStatus(d) === 'expired' }">{{ statusText[deliveryStatus(d)] }}</span>
          <small v-if="d.acked_at" class="hint"> {{ ago(d.acked_at) }}</small>
        </td>
      </tr>
    </tbody>
  </table>
  <p v-else-if="!loading" class="empty">No signals were delivered to your agents in the last 30 days.</p>
  <button v-if="activity.more" type="button" @click="older">Show older</button>
</template>
