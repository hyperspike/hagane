# bge-small-en-v1.5 test data

- `vocab.txt` is the WordPiece vocabulary of
  [BAAI/bge-small-en-v1.5](https://huggingface.co/BAAI/bge-small-en-v1.5)
  (MIT licence), revision `5c38ec7c405ec4b44b94cc5a9bb96e735b38267a`,
  sha256 `07eced375cec144d27c900241f3e339478dec958f92fddbc551f295c992038a3`.
- `bge-reference.json` holds token ids from Hugging Face `tokenizers` and
  CLS-pooled, L2-normalized embeddings from onnxruntime 1.31.0 (Python) for the
  same model's `onnx/model.onnx` (sha256
  `828e1496d7fabb79cfa4dcd84fa38625c0d3d21da474a00f08db0f559940cf35`).
  The Go tokenizer must reproduce the ids exactly; the Go provider must
  reproduce the vectors to within float tolerance.
- `generate_reference.py` regenerates it:
  `python generate_reference.py <model dir> bge-reference.json`, with
  `onnxruntime==1.31.0`, `tokenizers` and `numpy` installed and the model
  directory holding `tokenizer.json` and `model.onnx`.
