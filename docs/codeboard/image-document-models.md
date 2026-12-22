# Image and document models (survey)

Written 2026-11-27. This lists small open models that could classify images and extract content from documents, running either in-process through ONNX (`internal/embeddings/onnx.go`, the `onnx` build tag) or behind the Ollama endpoint (`CODEBOARD_OLLAMA_URL`). It was written from general knowledge, not from fetched model cards or benchmarks. Versions, sizes and licences change quickly, so check each model's current card before adopting it. Nothing here is a decision; record one in `docs/decisions/` if this work goes ahead.

## Constraints that shape the choice

These come from `docs/decisions/local-embeddings.md`:

- The default build is pure Go, static and cgo-free. ONNX models only run in the `make build-onnx` binary, which loads onnxruntime 1.31.
- Codeboard has a pure-Go WordPiece tokenizer (`internal/embeddings/wordpiece.go`), and nothing else. Models that need SentencePiece (SigLIP, DeBERTa-based GLiNER) or byte-level BPE (CLIP) would need another tokenizer written in Go. Hugging Face's Rust `tokenizers` was rejected because it adds a cgo dependency.
- Image preprocessing (resize and normalize) is easy in pure Go. Some OCR post-processing is not; see below.
- The Ollama path needs no new Go inference code, but the deployment has to run a model server.

## 1. Image classification and embeddings (ONNX)

| Model | Size | Licence | Notes |
| --- | --- | --- | --- |
| SigLIP / SigLIP 2 (Google) | ~90–400M base | Apache-2.0 | Zero-shot classification: embed the image and label prompts, then pick the nearest. Text tower uses SentencePiece. |
| CLIP (OpenAI, OpenCLIP) | ~150M+ | MIT / varies | Same zero-shot approach. Byte-level BPE tokenizer. |
| nomic-embed-vision v1.5 | ~90M | Apache-2.0 | Shares an embedding space with `nomic-embed-text` v1.5, the Ollama text model already evaluated (`docs/eval/`). Images and text would land in one pgvector space. It is not aligned with the ONNX default `bge-small-en-v1.5`. |
| Jina CLIP v2 | ~0.9B | CC-BY-NC | Multilingual, better on text-heavy images. Non-commercial licence. |
| MobileNetV3 / EfficientNet | 2–20M | Apache-2.0 | Fixed-class classifiers. Only worth it when fine-tuned on our own classes. |

## 2. OCR and layout (ONNX pipelines)

| Model | Licence | Notes |
| --- | --- | --- |
| PaddleOCR PP-OCRv4/v5, via RapidOCR's ONNX exports | Apache-2.0 | About 10–20 MB for detection plus recognition. Fast and accurate on CPU. Detection post-processing (DBNet: threshold, contours, polygon unclip) has to be reimplemented in Go. |
| docTR | Apache-2.0 | A similar detection and recognition pipeline, with ONNX export. |
| Docling models: Heron layout, TableFormer (IBM) | MIT / Apache-2.0 | The best open PDF-to-structure stack. Python-first. |
| Table Transformer (TATR, Microsoft) | MIT | Detects tables and their structure. |
| LayoutLMv3 | CC-BY-NC | Avoid: non-commercial weights. |
| Ultralytics YOLO, DocLayout-YOLO | AGPL-3.0 | Avoid for a distributed binary: AGPL. |

## 3. Small vision-language models (llama.cpp / Ollama, GGUF)

These do OCR, layout and extraction in one step: an image goes in and Markdown, JSON or DocTags come out. Structured output with a JSON schema makes field extraction straightforward.

- **Document-specialised:**
  - Granite-Docling-258M and SmolDocling-256M output DocTags covering tables, code and equations.
  - Florence-2 (230M and 770M, MIT) does OCR, OCR with regions, captioning and detection. ONNX exports also exist.
  - PaddleOCR-VL (~0.9B), DeepSeek-OCR (~3B), Nanonets-OCR (3B), olmOCR (7B) and dots.ocr are specialised for document OCR.
- **General small VLMs:**
  - Qwen2.5-VL and Qwen3-VL at 2–8B are the strongest all-rounders for document understanding.
  - Gemma 3 4B, MiniCPM-V, SmolVLM, Moondream 2 and granite-vision are smaller or more general alternatives.
  - The Ollama library carries several directly, for example `qwen2.5vl`, `gemma3`, `granite3.2-vision`, `moondream` and `minicpm-v`.

## 4. Extraction and classification on text, after OCR

- **GLiNER** (Apache-2.0, ~200–500M, exports to ONNX): zero-shot named-entity extraction with labels supplied at run time ("invoice number", "vendor", "date"). It is small, fast and accurate. Most checkpoints are DeBERTa-v3 and need a SentencePiece tokenizer.
- **GLiClass**: the same approach applied to zero-shot classification.
- **NuExtract** (0.5B–4B, GGUF available): fills a JSON template from text. Runs through Ollama or llama.cpp.
- **Embeddings plus a small classifier**: for fixed categories, logistic regression or kNN over vectors we already store is often enough, with no new model at all.

## Candidate stacks

- **Pure ONNX, in-process:** SigLIP 2 for image classification, RapidOCR (PP-OCR) for text, and GLiNER for fields. Everything is local and runs on CPU. The cost is two new tokenizers and DBNet post-processing in Go, all in the cgo `onnx` build.
- **Ollama:** Qwen2.5-VL (3B or 7B) or Granite-Docling for image-to-structured output. It needs the least code but is slower and uses more memory.
- **Hybrid:** classify every image cheaply in-process, or with nomic-embed-vision alongside `nomic-embed-text`. Then send only the documents that need structured extraction to a VLM through the worker queue.

## Open questions

- What inputs matter? Screenshots and diagrams in repositories, scanned documents, or PDFs.
- Is classification enough, or do we need fields extracted into memory records?
- Should images share the text embedding space (nomic-embed-vision) or use a separate per-model index, as `embedding-models.md` already allows?
