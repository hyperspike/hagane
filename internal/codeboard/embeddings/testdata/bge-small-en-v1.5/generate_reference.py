import json, sys
import numpy as np, onnxruntime as ort
from tokenizers import Tokenizer
d = sys.argv[1]; out = sys.argv[2]
tok = Tokenizer.from_file(d + "/tokenizer.json")
tok.enable_truncation(512)
texts = [
    "How do we roll back a bad migration?",
    "Represent this sentence for searching relevant passages: which retriever handles typos?",
    "func (s *Service) Search(ctx context.Context, q Query) ([]Result, error) { return nil, nil }",
    "Café naïve résumé — “smart quotes” and ½ fractions; Ångström ÉCOLE",
    "数据库 migration を実行する 한국어 текст",
    "tabs\tand\nnewlines\r\n plus \x00control\x07 chars and � replacement",
    "emoji 🚀 and symbols © ™ € $5.00 50% a+b=c x^2 ~home | pipe",
    "v1.2.3 CODEBOARD_OLLAMA_URL snake_case camelCaseIdentifier https://example.com/a?b=c#d",
    "supercalifragilisticexpialidocious " + "a"*120 + " end",
    "",
    " ".join(["word%d" % i for i in range(700)]),
]
toks = [{"text": t, "ids": tok.encode(t).ids} for t in texts]
sess = ort.InferenceSession(d + "/model.onnx")
embs = []
for t in toks[:4] + toks[9:]:
    ids = np.array([t["ids"]], dtype=np.int64)
    o = sess.run(None, {"input_ids": ids, "attention_mask": np.ones_like(ids), "token_type_ids": np.zeros_like(ids)})[0]
    v = o[0, 0]; v = v / np.linalg.norm(v)
    embs.append({"text": t["text"], "embedding": [round(float(x), 6) for x in v]})
json.dump({"tokens": toks, "embeddings": embs}, open(out, "w"), ensure_ascii=False, indent=1)
print([len(t["ids"]) for t in toks])
