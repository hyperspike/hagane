# Decision: in-process ONNX embeddings

Status: accepted (2026-11-26). The provider, configuration and evaluation are done. The container image is built by `Dockerfile.onnx` (2026-11-27); publishing it is not done (see "Not done").

## Context

Until now, semantic search needed an Ollama server reachable from both `serve` and the embedding worker. Without one, search is full-text and trigram only. Some deployments want hybrid search without operating a model server.

The default build has three constraints. These are why the provider looks the way it does:

- The Dockerfile builds with `CGO_ENABLED=0` and cross-compiles from `$BUILDPLATFORM` into `distroless/static`, which has no libc. The header promises one static binary for every component.
- Releases are built for `linux/amd64` and `linux/arm64`.
- The client is the same `codeboard` binary, and it is meant to stay static (`code-extraction.md`, "No cgo").

The usual Go bindings for onnxruntime (`github.com/yalue/onnxruntime_go`) need cgo to build, even though they load the library at run time.

## Decision

- **A new provider, `embeddings.Local`, behind the build tag `onnx`.** It is in `internal/embeddings/onnx.go`. The untagged `onnx_disabled.go` stub returns `ErrLocalUnsupported`, so the default build stays pure Go and static and does not link onnxruntime. `make build-onnx` produces `bin/codeboard-onnx` with `CGO_ENABLED=1`.
- **Configuration** (read by `serve` and `worker`): `CODEBOARD_EMBEDDING_PROVIDER=ollama|onnx`. When it is unset, the provider is `ollama` if `CODEBOARD_OLLAMA_URL` is set, and embeddings are disabled otherwise, exactly as before. The `onnx` provider reads:
  - `CODEBOARD_ONNX_MODEL_DIR` (required): a directory with `model.onnx` and `vocab.txt`, in Hugging Face's `onnx/` export layout.
  - `CODEBOARD_ONNXRUNTIME_LIB`: the shared library. The process loads only one library, and every provider in it must use the same one.
  - `CODEBOARD_ONNX_THREADS`: intra-op threads, default `GOMAXPROCS`. onnxruntime's own default is a thread per physical core, which `GOMAXPROCS` does not limit. The thread pools do not spin while idle (`session.intra_op.allow_spinning=0`), so the threads sleep between operators instead of busy-waiting.
  - `CODEBOARD_ONNX_CONCURRENCY`: simultaneous inference calls, default 1. Each call already uses all intra-op threads.
  - `CODEBOARD_ONNX_POOLING` (`cls`|`mean`), `CODEBOARD_ONNX_MAX_TOKENS` and `CODEBOARD_ONNX_LOWERCASE`: these default to the model's built-in settings and are required only for unknown models.
- **Default model: `bge-small-en-v1.5`** (BAAI, MIT licence, 384 dimensions, 133 MB fp32 ONNX). It uses CLS pooling with L2 normalization, an uncased vocabulary, 512 tokens of context, and the query instruction `Represent this sentence for searching relevant passages: `. Documents get no prefix. It is registered like any other model, with `codeboard embeddings add-model --name bge-small-en-v1.5`, under its own name, so its vectors never share an index with Ollama models. The 384 dimensions fit the existing schema: the `vector` column is untyped, and each model gets its own partial HNSW index (`embedding-models.md`).
- **onnxruntime 1.31.0.** `onnxruntime_go` v1.38.0 ships the 1.31 C API headers (`ORT_API_VERSION 31`). The shared library must be that version (`embeddings.OnnxRuntimeAPIVersion`).
- **A pure-Go WordPiece tokenizer** (`wordpiece.go`, untagged, so CI tests it without cgo). It is BERT's BasicTokenizer plus greedy longest-match WordPiece:
  - control characters are dropped and whitespace is normalized;
  - CJK ideographs are split out;
  - text is lowercased, with accents stripped through NFD;
  - punctuation is split off;
  - words over 100 characters become `[UNK]`.

  Inputs are truncated from the end to `MaxTokens`, like Ollama's `truncate: true`. Using Hugging Face's Rust `tokenizers` would have meant a second cgo dependency.
- **Cancellation:** a cancelled context terminates the running inference (`RunOptions.Terminate`), so `CODEBOARD_QUERY_EMBED_TIMEOUT` is enforced.
- **Dimension check:** an output with the wrong dimensions is `ErrDimensionMismatch`, a permanent job failure, as with Ollama.

## Verification

- `internal/embeddings/testdata/bge-small-en-v1.5/` holds the model's `vocab.txt` and reference output from Python (Hugging Face `tokenizers` and onnxruntime 1.31.0). The generator script is next to it.
- `TestWordPieceMatchesHuggingFace` requires identical token ids on 11 cases. It runs in the default `go test` with no cgo. The cases cover accents and smart quotes, CJK, Japanese, Korean and Cyrillic, control and replacement characters, emoji and symbols, identifiers and URLs, a word over 100 characters, the empty string, and truncation at 512 tokens.
- `make test-onnx` (`-tags onnx -race`) needs `CODEBOARD_TEST_ONNX_MODEL_DIR` and `CODEBOARD_ONNXRUNTIME_LIB`. It checks:
  - a padded batch of six texts against the reference vectors (cosine ≥ 0.9999 each);
  - that a query is more similar to a related document than to an unrelated one;
  - that an expired context terminates a 64 × 512-token batch and the provider still works afterwards;
  - that a misconfigured dimension count is `ErrDimensionMismatch`.

## Evaluation

This used the stage 02 harness (`integration/eval`), which now runs local models when `CODEBOARD_ONNX_MODEL_DIR` is set. Raw results are in `docs/eval/results-bge-small-en-v1.5.json`. The run was on 2026-11-26, in-process on an AMD Ryzen 9 5950X with onnxruntime's default threading.

All of the stage 02 report's caveats apply: 42 synthetic queries written by the system's author, with thresholds tuned on the same queries. Hybrid search now has three retrievers (full-text, trigram, vector), where the stage 02 nomic and qwen figures had two. So hybrid numbers compare only roughly with the stage 02 report. Vector-only numbers compare directly.

| Mode | recall@5 | MRR |
| --- | --- | --- |
| Vector only | 0.952 (nomic 0.810, qwen 0.988) | 0.550 (nomic 0.496, qwen 0.618) |
| Hybrid, no floor | 0.940 | 0.840 |
| **Hybrid, floor 0.60 (default)** | **0.964** | **0.894** |

- **Similarity floor 0.60.** Without a floor, unanswerable queries return 10 results, 6.8 of them from the vector retriever alone. At 0.60 they return 3.2, of which 0.2 are vector-only. The highest similarity for an unanswerable query was 0.64. The 10th percentile of relevant similarity is 0.587, and full-text covers what the floor drops. MRR peaks at 0.65 (0.913) but recall drops to 0.940 there.
- **Conflict threshold 0.75:** 5 detections, 4 true, precision 0.80, recall 0.50. At 0.70 there are 12 detections with precision 0.58 and recall 0.875. As with nomic, the review queue is kept short. The precision values rest on a handful of detections.
- **Latency:** the query embedding takes about 8 ms, measured as the vector-only search p50 including SQL. Hybrid search's p50 is 9 ms. Embedding all 67 memories took 0.7 s in batches of 8.

## Alternatives considered

- **cgo in the default build.** This would break the static client, the `distroless/static` image and the cross-compiled multi-arch release.
- **Pure-Go inference (GoMLX or hugot's Go backend).** It keeps one static binary, but it is expected to be several times slower on CPU. Query embedding is on the search path, so that latency counts. It was not measured.
- **An OpenAI-compatible HTTP provider** (llama.cpp, TEI, vLLM). It is a small change, but it still needs a model server, which is what this provider avoids. It is independent of this work and still worth adding.
- **In-database inference (PostgresML-style extensions).** It does not fit the pgvector and pgGraph image or the worker and RLS design.

## Not done

- **Container image variant in the release.** `Dockerfile.onnx` now builds the image (see "Container image" below). The release workflow, published multi-arch images and Helm values (provider, model) are still to do.
- **CI** does not build or vet the `onnx` tag yet. The tokenizer, pooling and configuration tests run in the default build.
- **English only.** `bge-small-en-v1.5` is an English model. Other ONNX encoders work through `CODEBOARD_ONNX_POOLING` and the related settings, but they need their own `knownModels` entry, or their dimensions and thresholds passed in through the environment, and their own evaluation.

## Container image

`Dockerfile.onnx` builds `codeboard-onnx` natively for each architecture (amd64, arm64). It uses `CGO_ENABLED=1 -tags onnx` and runs on `distroless/cc-debian12:nonroot`. The default `Dockerfile` stays static.

- **onnxruntime:** `libonnxruntime.so.1.31.0` comes from the onnxruntime 1.31.0 PyPI wheel, checked against PyPI's sha256. The wheel carries the same shared library as the native release. Microsoft's GitHub repository, and so its release tarballs, has returned 404 since 2026-11-17 ([onnx/onnx#8842](https://github.com/onnx/onnx/issues/8842)). The library needs glibc 2.28 and libstdc++, which the base provides.
- **Model:** `model.onnx` and `vocab.txt` come from BAAI/bge-small-en-v1.5 at the evaluated revision, checked against the hashes in `internal/embeddings/testdata/bge-small-en-v1.5/README.md`. They are bundled at `/models/bge-small-en-v1.5`. The image is 254 MB.
- **Configuration:** the image sets `CODEBOARD_EMBEDDING_PROVIDER=onnx` and the model and library paths. `serve`, `worker` and `graph worker` all run from it.
- **Use:** `deploy/lan/` is the first deployment built on it.
- **`nomic-embed-text`:** migrations register Ollama's model enabled. A deployment that only has ONNX must disable it (`codeboard embeddings disable nomic-embed-text`), or every write queues a job no worker takes.

