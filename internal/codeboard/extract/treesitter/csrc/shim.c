// Host interface of a grammar module. The host writes source into the buffer
// tsx_src returns, calls tsx_parse, and reads the flattened tree from
// tsx_buf: one call per file instead of one per node.
//
// Compiled once per grammar with -DTSX_LANGUAGE=tree_sitter_<name>.
#include <stdint.h>
#include <stdlib.h>
#include <tree_sitter/api.h>

#define EXPORT(n) __attribute__((export_name(n)))

const TSLanguage *TSX_LANGUAGE(void);

static TSParser *parser;
static uint32_t *buf;
static uint32_t cap, n;
static char *src;
static uint32_t srccap;
static uint32_t *stack;
static uint32_t stackcap;

enum { WORDS = 6, NAMED = 1, MISSING = 2, EXTRA = 4 };

static int reserve(uint32_t words) {
	if (n + words <= cap) return 1;
	uint32_t c = cap ? cap : 4096;
	while (n + words > c) c *= 2;
	uint32_t *b = realloc(buf, (size_t)c * 4);
	if (!b) return 0;
	buf = b;
	cap = c;
	return 1;
}

EXPORT("tsx_src") char *tsx_src(uint32_t len) {
	if (len > srccap) {
		free(src);
		src = malloc(len ? len : 1);
		srccap = src ? len : 0;
	}
	return src;
}

EXPORT("tsx_buf") uint32_t *tsx_buf(void) { return buf; }

EXPORT("tsx_symbol_count") uint32_t tsx_symbol_count(void) { return ts_language_symbol_count(TSX_LANGUAGE()); }

EXPORT("tsx_symbol_name") const char *tsx_symbol_name(uint32_t s) { return ts_language_symbol_name(TSX_LANGUAGE(), (TSSymbol)s); }

EXPORT("tsx_field_count") uint32_t tsx_field_count(void) { return ts_language_field_count(TSX_LANGUAGE()); }

EXPORT("tsx_field_name") const char *tsx_field_name(uint32_t f) { return ts_language_field_name_for_id(TSX_LANGUAGE(), (TSFieldId)f); }

// tsx_parse parses len bytes at tsx_src and writes every node in preorder as
// WORDS words:
//
//	0: symbol | field id << 16
//	1: parent record index (0xffffffff for the root)
//	2: start byte   3: end byte
//	4: start row    5: end row | flags << 24
//
// It returns the record count, or 0xffffffff if the language is unusable or
// memory ran out.
EXPORT("tsx_parse") uint32_t tsx_parse(uint32_t len) {
	if (!parser) {
		parser = ts_parser_new();
		if (!ts_parser_set_language(parser, TSX_LANGUAGE())) return 0xffffffff;
	}
	TSTree *t = ts_parser_parse_string(parser, NULL, src, len);
	if (!t) return 0xffffffff;
	TSTreeCursor c = ts_tree_cursor_new(ts_tree_root_node(t));
	uint32_t depth = 0, parent = 0xffffffff, rc = 0;
	n = 0;
	for (;;) {
		TSNode nd = ts_tree_cursor_current_node(&c);
		if (!reserve(WORDS)) { rc = 0xffffffff; break; }
		uint32_t me = n / WORDS;
		TSPoint sp = ts_node_start_point(nd), ep = ts_node_end_point(nd);
		uint32_t flags = (ts_node_is_named(nd) ? NAMED : 0) | (ts_node_is_missing(nd) ? MISSING : 0) |
		                 (ts_node_is_extra(nd) ? EXTRA : 0);
		buf[n++] = (uint32_t)ts_node_symbol(nd) | (uint32_t)ts_tree_cursor_current_field_id(&c) << 16;
		buf[n++] = parent;
		buf[n++] = ts_node_start_byte(nd);
		buf[n++] = ts_node_end_byte(nd);
		buf[n++] = sp.row;
		buf[n++] = (ep.row & 0xffffff) | flags << 24;
		if (ts_tree_cursor_goto_first_child(&c)) {
			if (depth >= stackcap) {
				uint32_t sc = stackcap ? stackcap * 2 : 256;
				uint32_t *s = realloc(stack, (size_t)sc * 4);
				if (!s) { rc = 0xffffffff; break; }
				stack = s;
				stackcap = sc;
			}
			stack[depth++] = parent;
			parent = me;
			continue;
		}
		int more = 1;
		while (!ts_tree_cursor_goto_next_sibling(&c)) {
			if (!ts_tree_cursor_goto_parent(&c)) { more = 0; break; }
			parent = stack[--depth];
		}
		if (!more) break;
	}
	ts_tree_cursor_delete(&c);
	ts_tree_delete(t);
	return rc ? rc : n / WORDS;
}
