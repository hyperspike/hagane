<script setup lang="ts">
// The one place HTML from the server is inserted (ui-security.md §2.2):
// the server has rendered and sanitized it already; here DOMPurify runs
// again, as the only thing the "hagane-html" Trusted Types policy does.
// `make web-check` refuses v-html and innerHTML anywhere else.
//
// Links into the SPA (a path on this origin) navigate in the router, not
// with a full page load. Mermaid blocks are drawn in sandboxed frames
// (lib/diagrams.ts).
import DOMPurify from "dompurify";
import { onBeforeUnmount, onMounted, ref, watch } from "vue";
import { mountDiagrams } from "@/lib/diagrams";
import { useRouter } from "vue-router";

const props = defineProps<{ html: string }>();
const el = ref<HTMLElement>();
const router = useRouter();

let unmountDiagrams = () => {};
function render() {
  if (!el.value) return;
  unmountDiagrams();
  el.value.innerHTML = toHTML(props.html) as string;
  unmountDiagrams = mountDiagrams(el.value);
}

function onClick(e: MouseEvent) {
  if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
  const a = (e.target as Element | null)?.closest("a");
  if (!a || a.target || !a.href) return;
  const u = new URL(a.href, window.location.href);
  if (u.origin !== window.location.origin || u.pathname.startsWith("/api/")) return;
  if (u.pathname === window.location.pathname && u.hash) return; // the browser scrolls
  e.preventDefault();
  void router.push(u.pathname + u.search + u.hash);
}

onMounted(render);
watch(() => props.html, render);
onBeforeUnmount(() => unmountDiagrams());
</script>

<script lang="ts">
// Module scope: a policy name can be created once per page.
const config = { FORBID_TAGS: ["style", "form"], FORBID_ATTR: ["style"] };
const policy = window.trustedTypes?.createPolicy("hagane-html", {
  createHTML: (s: string) => DOMPurify.sanitize(s, config) as unknown as string,
});
const toHTML = (s: string): unknown => (policy ? policy.createHTML(s) : DOMPurify.sanitize(s, config));
</script>

<template>
  <div ref="el" class="markdown" @click="onClick" />
</template>
