package embeddings

import (
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const bgeTestdata = "testdata/bge-small-en-v1.5"

type bgeReference struct {
	Tokens []struct {
		Text string  `json:"text"`
		IDs  []int64 `json:"ids"`
	} `json:"tokens"`
	Embeddings []struct {
		Text      string    `json:"text"`
		Embedding []float32 `json:"embedding"`
	} `json:"embeddings"`
}

func loadBGEReference(t *testing.T) bgeReference {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(bgeTestdata, "bge-reference.json"))
	if err != nil {
		t.Fatal(err)
	}
	var ref bgeReference
	if err := json.Unmarshal(raw, &ref); err != nil {
		t.Fatal(err)
	}
	return ref
}

// TestWordPieceMatchesHuggingFace compares the Go tokenizer with token ids
// produced by Hugging Face tokenizers for the real bge vocab, including
// accents, CJK, control characters, over-long words and truncation.
func TestWordPieceMatchesHuggingFace(t *testing.T) {
	tok, err := LoadWordPiece(filepath.Join(bgeTestdata, "vocab.txt"), true)
	if err != nil {
		t.Fatal(err)
	}
	ref := loadBGEReference(t)
	if len(ref.Tokens) < 10 {
		t.Fatalf("reference has %d cases", len(ref.Tokens))
	}
	for _, c := range ref.Tokens {
		got := tok.Encode(c.Text, 512)
		if !slices.Equal(got, c.IDs) {
			t.Errorf("Encode(%.40q):\n got %v\nwant %v", c.Text, got, c.IDs)
		}
	}
}

func TestWordPieceSmallVocab(t *testing.T) {
	vocab := "[PAD]\n[UNK]\n[CLS]\n[SEP]\nun\n##aff\n##able\nhello\n,\n!\ncafe\n"
	tok, err := ReadWordPiece(strings.NewReader(vocab), true)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		in   string
		max  int
		want []int64
	}{
		{"unaffable", 0, []int64{2, 4, 5, 6, 3}},
		{"Hello, CAFÉ!", 0, []int64{2, 7, 8, 10, 9, 3}},
		{"unknownword", 0, []int64{2, 1, 3}},
		{"hello hello hello", 3, []int64{2, 7, 3}},
		{"", 0, []int64{2, 3}},
	}
	for _, c := range cases {
		if got := tok.Encode(c.in, c.max); !slices.Equal(got, c.want) {
			t.Errorf("Encode(%q, %d) = %v, want %v", c.in, c.max, got, c.want)
		}
	}
	cased, err := ReadWordPiece(strings.NewReader(vocab), false)
	if err != nil {
		t.Fatal(err)
	}
	if got := cased.Encode("Hello", 0); !slices.Equal(got, []int64{2, 1, 3}) {
		t.Errorf("cased Encode(Hello) = %v, want [CLS] [UNK] [SEP]", got)
	}
}

func TestReadWordPieceRequiresSpecialTokens(t *testing.T) {
	if _, err := ReadWordPiece(strings.NewReader("[CLS]\n[SEP]\n"), true); err == nil {
		t.Fatal("vocab without [UNK] accepted")
	}
}

func TestPool(t *testing.T) {
	// batch 2, seq 2, dims 2; row 1 has one padding token.
	hidden := []float32{3, 4, 1, 0, 0, 2, 9, 9}
	mask := [][]int64{{1, 1}, {1, 0}}
	cls := pool(hidden, mask, 2, 2, PoolCLS)
	if !close2(cls[0], 0.6, 0.8) || !close2(cls[1], 0, 1) {
		t.Errorf("cls pooling = %v", cls)
	}
	mean := pool(hidden, mask, 2, 2, PoolMean)
	// row 0 mean (2, 2) → (√½, √½); row 1 ignores the padded (9, 9).
	if !close2(mean[0], math.Sqrt2/2, math.Sqrt2/2) || !close2(mean[1], 0, 1) {
		t.Errorf("mean pooling = %v", mean)
	}
}

func close2(v []float32, a, b float64) bool {
	return math.Abs(float64(v[0])-a) < 1e-6 && math.Abs(float64(v[1])-b) < 1e-6
}

func TestPadBatch(t *testing.T) {
	ids, attn, types, mask, seq := padBatch([][]int64{{2, 7, 3}, {2, 3}})
	if seq != 3 || !slices.Equal(ids, []int64{2, 7, 3, 2, 3, 0}) ||
		!slices.Equal(attn, []int64{1, 1, 1, 1, 1, 0}) || !slices.Equal(types, make([]int64, 6)) ||
		!slices.Equal(mask[1], []int64{1, 1, 0}) {
		t.Errorf("padBatch = %v %v %v %v %d", ids, attn, types, mask, seq)
	}
}

func TestLocalConfigValidate(t *testing.T) {
	dir := t.TempDir()
	cfg, _ := KnownLocal("bge-small-en-v1.5")
	cfg.ModelDir = dir
	if err := cfg.Validate(); err == nil {
		t.Fatal("empty model directory accepted")
	}
	for _, f := range []string{"model.onnx", "vocab.txt"} {
		if err := os.WriteFile(filepath.Join(dir, f), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	bad := cfg
	bad.Pooling = "max"
	if bad.Validate() == nil {
		t.Error("unknown pooling accepted")
	}
	bad = cfg
	bad.MaxTokens = 1
	if bad.Validate() == nil {
		t.Error("max tokens 1 accepted")
	}
}

func TestKnownLocalModelsAreKnownModels(t *testing.T) {
	for name := range knownLocal {
		d, ok := KnownModel(name)
		if !ok {
			t.Errorf("local model %s has no knownModels entry", name)
			continue
		}
		if err := d.Validate(); err != nil {
			t.Error(err)
		}
	}
}

func TestNewLocalWithoutTag(t *testing.T) {
	if onnxBuilt {
		t.Skip("built with the onnx tag")
	}
	if _, err := NewLocal(Model{}, LocalConfig{}); !errors.Is(err, ErrLocalUnsupported) {
		t.Fatalf("NewLocal without onnx tag: %v", err)
	}
}
