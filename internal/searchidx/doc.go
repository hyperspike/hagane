// Package searchidx is Hagane's distributed issue index
// (docs/design/search.md, P5): Bleve shards held by Hagane's own nodes,
// shaped like gitdb.
//
// A repo's issues are in one shard (ShardOf), and each shard has a few
// replicas. Postgres says which node holds which (search_replicas,
// migration 00088): a node claims a free replica, or a dead node's, by
// compare-and-swap on its epoch. There is no consensus among the nodes:
// every replica indexes for itself from Postgres, a scan of the shard's
// issues and then the change log, and is searched once it has caught up.
// Losing one loses nothing, and nothing is backed up.
//
// A search (Index.SearchIssues) is given the repos the request may read.
// It goes over gRPC to a replica of each of their shards, which matches
// only in those repos, and merges what they give: ids, never text. The
// server reads each page from Postgres under RLS. When a shard has no
// replica to ask, the search is search.ErrIndexUnavailable and the server
// asks Postgres instead.
package searchidx
