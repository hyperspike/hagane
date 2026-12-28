<script setup lang="ts">
// A security advisory's fields, for a report, a new draft or an edit: the
// summary and description, the severity (a CVSS 3 vector, or a severity
// alone), CWE ids and the affected packages.
import MarkdownInput from "@/components/MarkdownInput.vue";
import { ECOSYSTEMS, SEVERITIES, type AdvisoryForm } from "@/lib/advisories";

const form = defineModel<AdvisoryForm>({ required: true });
defineProps<{ idPrefix: string }>();

function addPackage() {
  form.value.packages.push({ ecosystem: "npm", name: "", range: "", patched: "" });
}
</script>

<template>
  <div class="fields">
    <div class="field">
      <label :for="`${idPrefix}-summary`">Summary</label>
      <input :id="`${idPrefix}-summary`" v-model="form.summary" class="input" maxlength="1024" required placeholder="Path traversal in the archive route" />
    </div>
    <div class="field">
      <label :for="`${idPrefix}-description`">Description</label>
      <MarkdownInput :id="`${idPrefix}-description`" v-model="form.description" rows="10" placeholder="What is affected, how it can be exploited, and how to fix or work around it." />
    </div>
    <div class="row">
      <div class="field grow">
        <label :for="`${idPrefix}-vector`">CVSS 3 vector <span class="muted">(optional)</span></label>
        <input :id="`${idPrefix}-vector`" v-model="form.vector" class="input mono" maxlength="200" placeholder="CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H" />
        <p class="small secondary hint">The score and severity are worked out from it.</p>
      </div>
      <div class="field">
        <label :for="`${idPrefix}-severity`">Or a severity</label>
        <select :id="`${idPrefix}-severity`" v-model="form.severity" class="input" :disabled="!!form.vector.trim()">
          <option value="">None</option>
          <option v-for="(w, k) in SEVERITIES" :key="k" :value="k">{{ w }}</option>
        </select>
      </div>
    </div>
    <div class="field">
      <label :for="`${idPrefix}-cwes`">Weaknesses <span class="muted">(CWE ids, optional)</span></label>
      <input :id="`${idPrefix}-cwes`" v-model="form.cwes" class="input" placeholder="CWE-22, CWE-79" />
    </div>
    <fieldset class="packages">
      <legend class="strong">Affected packages</legend>
      <p v-if="!form.packages.length" class="small secondary">None yet.</p>
      <div v-for="(p, i) in form.packages" :key="i" class="pkg">
        <select v-model="p.ecosystem" class="input" :aria-label="`Package ${i + 1}'s ecosystem`">
          <option v-for="(w, k) in ECOSYSTEMS" :key="k" :value="k">{{ w }}</option>
        </select>
        <input v-model="p.name" class="input mono grow" maxlength="1024" placeholder="Package name" :aria-label="`Package ${i + 1}'s name`" />
        <input v-model="p.range" class="input mono" maxlength="200" placeholder=">= 1.0.0, < 1.2.3" :aria-label="`Package ${i + 1}'s affected versions`" />
        <input v-model="p.patched" class="input mono" maxlength="200" placeholder="1.2.3" :aria-label="`Package ${i + 1}'s patched versions`" />
        <button type="button" class="btn btn-small" :aria-label="`Remove package ${i + 1}`" @click="form.packages.splice(i, 1)">Remove</button>
      </div>
      <p><button type="button" class="btn btn-small" @click="addPackage">Add a package</button></p>
      <p class="small secondary hint">Affected versions are "= 1.2.0", or "&gt;= 1.0.0", "&lt; 1.2.3" or "&lt;= 1.2.2", or a lower and an upper bound with a comma.</p>
    </fieldset>
  </div>
</template>

<style scoped>
.fields {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
}

.row,
.pkg {
  display: flex;
  gap: var(--space-2);
  align-items: flex-start;
  flex-wrap: wrap;
}

.grow {
  flex: 1;
  min-width: 12rem;
}

.hint {
  margin: var(--space-1) 0 0;
}

.packages {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
  margin: 0;
  padding: 0;
  border: 0;
}

.packages p {
  margin: 0;
}
</style>
