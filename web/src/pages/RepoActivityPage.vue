<script setup lang="ts">
// The repo's activity (listRepoActivity): what happened here, newest
// first. Every line is in this repo, so none names it.
import { api } from "@/api/client";
import ActivityFeed, { type FeedQuery } from "@/components/ActivityFeed.vue";
import { call } from "@/lib/load";
import { useRepo } from "@/lib/repo";

const { ref: repoRef } = useRepo();
const activity = (query: FeedQuery) => call(api.GET("/repos/{owner}/{repo}/activity", { params: { path: repoRef.value, query } }));
</script>

<template>
  <div class="container page">
    <p class="small"><RouterLink :to="{ name: 'repo-contributors', params: { owner: repoRef.owner, repo: repoRef.repo } }">Contributor graphs</RouterLink></p>
    <ActivityFeed
      :source="`repo:${repoRef.owner}/${repoRef.repo}`"
      :load="activity"
      :show-repo="false"
      label="Repository activity"
      empty="Nothing has happened in this repository that you can see yet."
    />
  </div>
</template>
