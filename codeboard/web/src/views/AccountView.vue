<script setup lang="ts">
import { computed } from 'vue'
import { useRoute } from 'vue-router'
import { api, call } from '@/api/client'
import { session, csrfToken } from '@/api/session'
import { useAsync, qs } from '@/lib/useAsync'
import { useTitle } from '@/lib/title'
import { ts } from '@/lib/format'
import { base } from '@/lib/base'
import ErrorBanner from '@/components/ErrorBanner.vue'
import Loading from '@/components/Loading.vue'

useTitle(() => 'Account')
const route = useRoute()
const { data, error, loading } = useAsync(() => call(api.GET('/account')), () => 'account')

// The server-rendered SSO link flow returns here with ?ok= or ?err=.
const accountErrors: Record<string, string> = {
  linked_elsewhere: 'That identity is already linked to a different Codeboard account, so nothing was changed.',
  stale: 'Your identity provider did not confirm a fresh sign-in. Try Connect again and enter your credentials when asked.',
  failed: 'Connecting SSO failed. Nothing was changed.',
}
const linkError = computed(() => accountErrors[qs(route.query.err)] ?? '')
const linked = computed(() => qs(route.query.ok) === 'linked')
const method = computed(() => data.value?.sign_in_method ?? session.info?.sign_in_method ?? '')
const linkAction = (provider: string) => `${base}/account/link/${encodeURIComponent(provider)}`
</script>

<template>
  <h1>Account</h1>
  <p v-if="linked" class="flash ok" role="status">SSO connected. You can now sign in with your identity provider; your memories and roles stay with this account.</p>
  <p v-if="linkError" class="flash err" role="alert">{{ linkError }}</p>
  <Loading :loading="loading" />
  <ErrorBanner :error="error" />
  <p v-if="session.info">Signed in as <strong>{{ session.info.principal.display_name }}</strong> ({{ session.info.principal.kind }}).</p>
  <template v-if="data">
    <p>Signed in with {{ method === 'sso' ? 'single sign-on' : 'a personal access token' }}.</p>
    <h2>Linked identities</h2>
    <ul v-if="data.identities.length"><li v-for="i in data.identities" :key="i.issuer + i.subject"><code>{{ i.issuer }}</code> · {{ ts(i.linked_at) }}</li></ul>
    <p v-else>No single-sign-on identity is linked to this account.</p>
    <template v-if="data.providers.length">
      <h2>Connect SSO</h2>
      <p>You will be asked to sign in again at your identity provider, so both identities are proven now. The identity is attached to <strong>this</strong> account; nothing is matched by email, and an identity already linked elsewhere is refused.</p>
      <form v-for="p in data.providers" :key="p.id" method="post" :action="linkAction(p.id)" class="inline-form">
        <input type="hidden" name="csrf" :value="csrfToken()">
        <button type="submit">Connect {{ p.display_name }}</button>
      </form>
    </template>
  </template>
  <form v-if="session.info?.auth_method === 'session'" method="post" :action="`${base}/logout`" class="inline-form">
    <input type="hidden" name="csrf" :value="csrfToken()">
    <button type="submit">Sign out</button>
  </form>
</template>
