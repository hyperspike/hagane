-- name: FuzzyFindCodeNodes :many
-- Trigram (pg_trgm word_similarity) matches of a query against node names
-- and qualified names in one graph, best first. File paths are matched
-- through file nodes, whose name is the path; matching every symbol's
-- file_path would rank all of a file's symbols alike. graph_id is
-- required: it is the leakproof btree prefilter that bounds the scan, since
-- RLS keeps the planner from using any index for word_similarity (see
-- docs/decisions/fuzzy-matching.md). Matching ignores case. Ties on the
-- best-fragment score (common: "parsConfg" scores the same against
-- parseConfigFile and internal/config/parse.go) go to the name that
-- resembles the query as a whole, then to the better-connected node.
-- @file_like, unless empty, is a LIKE pattern the node's file must match.
SELECT sqlc.embed(code_nodes), m.similarity::real AS similarity
FROM code_nodes
CROSS JOIN LATERAL (
    SELECT greatest(word_similarity(@query::text, code_nodes.name),
                    word_similarity(@query::text, coalesce(code_nodes.qualified_name, ''))) AS similarity
) AS m
WHERE code_nodes.graph_id = @graph_id
  AND (cardinality(@kinds::text[]) = 0 OR code_nodes.kind = ANY(@kinds::text[]))
  AND m.similarity >= @min_similarity::real
  AND (@file_like::text = '' OR code_nodes.file_path LIKE @file_like::text)
ORDER BY m.similarity DESC, similarity(@query::text, code_nodes.name) DESC, code_nodes.degree DESC, code_nodes.key
LIMIT @max_rows;
