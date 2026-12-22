<script setup lang="ts">
// A node's source (getGraphSource), at the commit its graph reflects, with
// a few lines around it; each line number opens the file at that line.
import { computed, ref } from "vue";
import { api } from "@/api/client";
import type { GraphNode } from "@/api/types";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import { blobLink, type RepoRef } from "@/lib/links";
import { call, useLoad } from "@/lib/load";

const props = defineProps<{ repo: RepoRef; gitRef: string; node: GraphNode }>();
const context = ref(3);
const MAX = 50000;
const full = ref(false);

const source = useLoad(
  () => [props.repo, props.gitRef, props.node.key, context.value, full.value],
  () =>
    call(
      api.GET("/repos/{owner}/{repo}/graph/nodes/{key}/source", {
        params: { path: { ...props.repo, key: props.node.key }, query: { ref: props.gitRef, context: context.value, ...(full.value ? { max_chars: MAX } : {}) } },
      }),
    ),
);
const lines = computed(() => {
  const t = source.data?.text ?? "";
  return (t.endsWith("\n") ? t.slice(0, -1) : t).split("\n");
});
const width = computed(() => String((source.data?.start_line ?? 1) + lines.value.length).length);
// The node's own lines, as against the context around them.
const own = (n: number) => !props.node.start_line || (n >= props.node.start_line && n <= (props.node.end_line ?? props.node.start_line));
</script>

<template>
  <section class="box" aria-labelledby="source-h">
    <header class="box-header">
      <Icon name="code" class="secondary" />
      <h2 id="source-h" class="h">Source</h2>
      <span v-if="source.data" class="muted small mono ellipsis">{{ source.data.file }}:{{ source.data.start_line }}–{{ source.data.end_line }}</span>
      <span class="spacer" />
      <label class="muted small ctx">
        Context
        <select v-model.number="context" class="input input-small" aria-label="Lines of context">
          <option :value="0">none</option>
          <option :value="3">3 lines</option>
          <option :value="10">10 lines</option>
          <option :value="25">25 lines</option>
        </select>
      </label>
      <RouterLink v-if="source.data" :to="blobLink(repo, gitRef, source.data.file, node.start_line)" class="btn btn-small">Open file</RouterLink>
    </header>
    <ErrorState v-if="source.error" :error="source.error" />
    <Loading v-else-if="source.loading && !source.data" />
    <template v-else-if="source.data">
      <p v-if="source.data.note" class="box-row muted small note">{{ source.data.note }}</p>
      <div class="code-scroll">
        <table class="code-table">
          <tbody>
            <tr v-for="(line, i) in lines" :key="i" :class="{ context: !own(source.data.start_line + i) }">
              <td class="code-num" :style="{ minWidth: `${width + 4}ch` }">
                <RouterLink :to="blobLink(repo, gitRef, source.data.file, source.data.start_line + i)" :aria-label="`Line ${source.data.start_line + i}`">{{
                  source.data.start_line + i
                }}</RouterLink>
              </td>
              <td class="code-line">{{ line }}</td>
            </tr>
          </tbody>
        </table>
      </div>
      <p v-if="source.data.truncated" class="box-row small more">
        <span class="muted">The source is cut short.</span>
        <button v-if="!full" type="button" class="btn btn-small" :disabled="source.loading" @click="full = true">Show it all</button>
      </p>
    </template>
  </section>
</template>

<style scoped>
.h {
  margin: 0;
  font-size: var(--font-size-base);
}

.ctx {
  display: inline-flex;
  align-items: center;
  gap: 6px;
}

.input-small {
  height: var(--control-height-small);
  padding: 0 6px;
}

.note,
.more {
  margin: 0;
}

.more {
  display: flex;
  align-items: center;
  gap: var(--space-3);
}

.code-scroll {
  overflow-x: auto;
  padding-block: 6px;
}


.context .code-line {
  color: var(--color-text-muted);
}
</style>
