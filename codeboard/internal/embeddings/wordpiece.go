package embeddings

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// WordPiece is a BERT tokenizer (BasicTokenizer followed by greedy
// longest-match-first WordPiece), matching Hugging Face's BertTokenizer with
// tokenize_chinese_chars=true. It is pure Go so it can be tested without the
// ONNX runtime; the onnx provider feeds its output to the model.
type WordPiece struct {
	vocab map[string]int64
	// Lowercase lowercases text and strips accents (BertTokenizer's
	// do_lower_case with strip_accents unset).
	lowercase bool
	cls, sep  int64
	unk       int64
}

// maxWordChars is BertTokenizer's max_input_chars_per_word: longer words
// become [UNK].
const maxWordChars = 100

// LoadWordPiece reads a BERT vocab.txt (one token per line, id = line number).
func LoadWordPiece(path string, lowercase bool) (*WordPiece, error) {
	f, err := os.Open(path) //nolint:gosec // G304: operator-supplied model path
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return ReadWordPiece(f, lowercase)
}

// ReadWordPiece reads a BERT vocab from r. The vocab must contain [CLS],
// [SEP] and [UNK].
func ReadWordPiece(r io.Reader, lowercase bool) (*WordPiece, error) {
	vocab := map[string]int64{}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 1024), 1<<20)
	var id int64
	for sc.Scan() {
		tok := strings.TrimRight(sc.Text(), "\r")
		if _, dup := vocab[tok]; !dup {
			vocab[tok] = id
		}
		id++
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("read vocab: %w", err)
	}
	w := &WordPiece{vocab: vocab, lowercase: lowercase}
	for _, s := range []struct {
		name string
		dst  *int64
	}{{"[CLS]", &w.cls}, {"[SEP]", &w.sep}, {"[UNK]", &w.unk}} {
		v, ok := vocab[s.name]
		if !ok {
			return nil, fmt.Errorf("vocab has no %s token", s.name)
		}
		*s.dst = v
	}
	return w, nil
}

// Encode returns [CLS] tokens [SEP], truncated to at most maxLen ids
// (maxLen < 2 means no limit). Truncation keeps the beginning of the text,
// like Ollama's truncate=true.
func (w *WordPiece) Encode(text string, maxLen int) []int64 {
	ids := []int64{w.cls}
	limit := maxLen - 1 // room for [SEP]
	for _, word := range w.basicTokens(text) {
		for _, id := range w.wordPiece(word) {
			if maxLen >= 2 && len(ids) >= limit {
				return append(ids, w.sep)
			}
			ids = append(ids, id)
		}
	}
	return append(ids, w.sep)
}

// basicTokens cleans, optionally lowercases and de-accents, and splits text
// on whitespace and punctuation. CJK ideographs become single-rune tokens.
func (w *WordPiece) basicTokens(text string) []string {
	var b strings.Builder
	for _, r := range text {
		switch {
		case r == 0 || r == 0xFFFD || isControl(r):
			continue
		case isWhitespace(r):
			b.WriteByte(' ')
		case isCJK(r):
			b.WriteByte(' ')
			b.WriteRune(r)
			b.WriteByte(' ')
		default:
			b.WriteRune(r)
		}
	}
	var out []string
	for _, word := range strings.Fields(b.String()) {
		if w.lowercase {
			word = stripAccents(strings.ToLower(word))
		}
		out = append(out, splitPunct(word)...)
	}
	return out
}

func (w *WordPiece) wordPiece(word string) []int64 {
	runes := []rune(word)
	if len(runes) > maxWordChars {
		return []int64{w.unk}
	}
	var ids []int64
	for start := 0; start < len(runes); {
		end := len(runes)
		found := int64(-1)
		for ; end > start; end-- {
			sub := string(runes[start:end])
			if start > 0 {
				sub = "##" + sub
			}
			if id, ok := w.vocab[sub]; ok {
				found = id
				break
			}
		}
		if found < 0 {
			return []int64{w.unk}
		}
		ids = append(ids, found)
		start = end
	}
	return ids
}

func stripAccents(s string) string {
	var b strings.Builder
	for _, r := range norm.NFD.String(s) {
		if !unicode.Is(unicode.Mn, r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func splitPunct(word string) []string {
	var out []string
	start := -1
	for i, r := range word {
		if isPunct(r) {
			if start >= 0 {
				out = append(out, word[start:i])
				start = -1
			}
			out = append(out, string(r))
			continue
		}
		if start < 0 {
			start = i
		}
	}
	if start >= 0 {
		out = append(out, word[start:])
	}
	return out
}

// The character classes below follow BertTokenizer (_is_whitespace,
// _is_control, _is_punctuation, _is_chinese_char).

func isWhitespace(r rune) bool {
	return r == ' ' || r == '\t' || r == '\n' || r == '\r' || unicode.Is(unicode.Zs, r)
}

func isControl(r rune) bool {
	if r == '\t' || r == '\n' || r == '\r' {
		return false
	}
	return unicode.In(r, unicode.Cc, unicode.Cf, unicode.Co, unicode.Cs)
}

func isPunct(r rune) bool {
	if (r >= 33 && r <= 47) || (r >= 58 && r <= 64) || (r >= 91 && r <= 96) || (r >= 123 && r <= 126) {
		return true
	}
	return unicode.IsPunct(r)
}

func isCJK(r rune) bool {
	return (r >= 0x4E00 && r <= 0x9FFF) || (r >= 0x3400 && r <= 0x4DBF) ||
		(r >= 0x20000 && r <= 0x2A6DF) || (r >= 0x2A700 && r <= 0x2B73F) ||
		(r >= 0x2B740 && r <= 0x2B81F) || (r >= 0x2B820 && r <= 0x2CEAF) ||
		(r >= 0xF900 && r <= 0xFAFF) || (r >= 0x2F800 && r <= 0x2FA1F)
}
