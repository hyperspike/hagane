<script setup lang="ts">
// Enterprise settings › Licence: the cell's licence, its seats and when it
// ends. The cell's operator installs licences (hagane licence install, or
// HAGANE_LICENCE_FILE); nothing here changes one.
import ErrorState from "@/components/ErrorState.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { useEnterprise } from "@/lib/enterprise";
import { daysLeft, seatsText, STATE_LABEL } from "@/lib/licence";
import { loadLicence } from "@/lib/licenceLoad";
import { useLoad } from "@/lib/load";

const { slug } = useEnterprise();
const lic = useLoad(
  () => slug.value,
  async () => {
    const l = await loadLicence(slug.value, true);
    if (!l) throw new Error("The licence couldn't be read.");
    return l;
  },
);
const day = (at?: string) => (at ? new Date(at).toLocaleDateString(undefined, { dateStyle: "long" }) : "");
</script>

<template>
  <div class="stack">
    <div>
      <h2 class="h">Licence</h2>
      <p class="secondary small intro">
        Hagane is open source, and doesn't enforce a licence unless its operators set HAGANE_LICENCE_ENFORCE=1. Enforced, Hagane checks its licence on this
        server, without calling out: a server with none runs a 30-day trial, and when a licence expires everything keeps working for 30 days; then Hagane is
        read-only until a new licence is installed. Reading, cloning, signing in and exporting an organization always work.
      </p>
    </div>
    <ErrorState v-if="lic.error" :error="lic.error" />
    <Loading v-else-if="!lic.data" />
    <section v-else class="box" aria-labelledby="lic-h">
      <div class="box-header bar"><h3 id="lic-h" class="hh">{{ STATE_LABEL[lic.data.state] }}</h3></div>
      <dl class="pad facts">
        <template v-if="lic.data.customer">
          <dt>Licensed to</dt>
          <dd>{{ lic.data.customer }}</dd>
          <dt>Runs</dt>
          <dd>{{ day(lic.data.starts) }} to {{ day(lic.data.expires) }}</dd>
        </template>
        <dt>Seats</dt>
        <dd>{{ seatsText(lic.data) }}. Bots and agents take no seat.</dd>
        <template v-if="lic.data.ends && lic.data.state !== 'valid'">
          <dt>{{ lic.data.state === "trial" ? "Trial ends" : lic.data.state === "grace" ? "Read-only from" : "Expires" }}</dt>
          <dd>{{ day(lic.data.ends) }}, in {{ daysLeft(lic.data.ends) }} days</dd>
        </template>
        <template v-if="lic.data.installed_at && lic.data.customer">
          <dt>Installed</dt>
          <dd><RelTime :at="lic.data.installed_at" /> by {{ lic.data.installed_by }}</dd>
        </template>
        <template v-if="lic.data.notes">
          <dt>Notes</dt>
          <dd class="notes">{{ lic.data.notes }}</dd>
        </template>
      </dl>
      <p v-if="lic.data.tampered" class="pad text-danger" role="alert">The installed licence doesn't verify on this server, so it counts as none. Install it again.</p>
      <p v-if="lic.data.reason" class="pad" :class="{ 'text-danger': lic.data.read_only }">{{ lic.data.reason }}</p>
      <p class="pad small secondary">
        Your server's operator installs a licence with <code>hagane licence install &lt;file&gt;</code>, or by setting <code>HAGANE_LICENCE_FILE</code>.
      </p>
    </section>
  </div>
</template>

<style scoped>
.h {
  margin: 0;
  font-size: var(--font-size-h3);
  font-weight: normal;
}

.intro {
  margin: var(--space-1) 0 0;
}

.hh {
  margin: 0;
  font-size: var(--font-size-base);
}

.facts {
  display: grid;
  grid-template-columns: max-content 1fr;
  gap: var(--space-1) var(--space-3);
  margin: 0;
}

.facts dt {
  color: var(--color-text-secondary);
}

.facts dd {
  margin: 0;
}

.notes {
  white-space: pre-wrap;
}

.pad + .pad {
  padding-top: 0;
}
</style>
