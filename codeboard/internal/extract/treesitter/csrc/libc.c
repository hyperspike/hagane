// Minimal freestanding C library for the tree-sitter runtime and grammars on
// wasm32. Modules import nothing from the host: no files, clocks or output.
#include <stddef.h>
#include <stdint.h>
#include <stdarg.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <time.h>
#include <wctype.h>

extern unsigned char __heap_base;
static uintptr_t heap_top, heap_end;

// Allocator: segregated free lists. Class k holds blocks of 16<<k bytes,
// header included, up to 16<<(NCLASS-1) (4 MiB). Larger blocks keep their
// exact size and go on a first-fit list when freed.
#define NCLASS 19
typedef struct hdr {
	uint32_t cls;  // size class, or NCLASS for a large block
	uint32_t size; // usable bytes
	struct hdr *next; // free-list link while free
	uint32_t pad;
} hdr; // 16 bytes on wasm32, keeping payloads 16-byte aligned

static hdr *freelist[NCLASS];
static hdr *large;

static void *grow(size_t n) {
	if (!heap_top) heap_top = heap_end = ((uintptr_t)&__heap_base + 15) & ~(uintptr_t)15;
	if (n > SIZE_MAX - heap_top) return NULL;
	if (heap_top + n > heap_end) {
		size_t need = heap_top + n - heap_end;
		size_t pages = (need + 65535) / 65536;
		if (pages < 16) pages = 16;
		if (__builtin_wasm_memory_grow(0, pages) == (size_t)-1) return NULL;
		heap_end += pages * 65536;
	}
	void *p = (void *)heap_top;
	heap_top += n;
	return p;
}

void *malloc(size_t n) {
	if (n == 0) n = 1;
	if (n > 0x7fffffff) return NULL;
	size_t total = n + sizeof(hdr);
	uint32_t k = 0;
	while (k < NCLASS && ((size_t)16 << k) < total) k++;
	hdr *h;
	if (k < NCLASS) {
		if ((h = freelist[k])) {
			freelist[k] = h->next;
		} else if (!(h = grow((size_t)16 << k))) {
			return NULL;
		}
		h->cls = k;
		h->size = (uint32_t)(((size_t)16 << k) - sizeof(hdr));
		return h + 1;
	}
	for (hdr **pp = &large; *pp; pp = &(*pp)->next) {
		if ((*pp)->size >= n) {
			h = *pp;
			*pp = h->next;
			return h + 1;
		}
	}
	total = (total + 15) & ~(size_t)15;
	if (!(h = grow(total))) return NULL;
	h->cls = NCLASS;
	h->size = (uint32_t)(total - sizeof(hdr));
	return h + 1;
}

void free(void *p) {
	if (!p) return;
	hdr *h = (hdr *)p - 1;
	if (h->cls < NCLASS) {
		h->next = freelist[h->cls];
		freelist[h->cls] = h;
	} else {
		h->next = large;
		large = h;
	}
}

void *calloc(size_t a, size_t b) {
	if (b && a > SIZE_MAX / b) return NULL;
	void *p = malloc(a * b);
	if (p) memset(p, 0, a * b);
	return p;
}

void *realloc(void *p, size_t n) {
	if (!p) return malloc(n);
	hdr *h = (hdr *)p - 1;
	if (n <= h->size) return p;
	void *q = malloc(n);
	if (q) {
		memcpy(q, p, h->size);
		free(p);
	}
	return q;
}

// Built with -mbulk-memory, so these builtins lower to memory.copy and
// memory.fill rather than calling back into themselves.
void *memcpy(void *d, const void *s, size_t n) { return __builtin_memcpy(d, s, n); }
void *memmove(void *d, const void *s, size_t n) { return __builtin_memmove(d, s, n); }
void *memset(void *d, int c, size_t n) { return __builtin_memset(d, c, n); }

int memcmp(const void *a, const void *b, size_t n) {
	const unsigned char *x = a, *y = b;
	for (size_t i = 0; i < n; i++)
		if (x[i] != y[i]) return x[i] - y[i];
	return 0;
}

size_t strlen(const char *s) {
	size_t n = 0;
	while (s[n]) n++;
	return n;
}

int strcmp(const char *a, const char *b) {
	while (*a && *a == *b) a++, b++;
	return (unsigned char)*a - (unsigned char)*b;
}

int strncmp(const char *a, const char *b, size_t n) {
	for (; n; n--, a++, b++)
		if (*a != *b || !*a) return (unsigned char)*a - (unsigned char)*b;
	return 0;
}

char *strncpy(char *d, const char *s, size_t n) {
	size_t i = 0;
	for (; i < n && s[i]; i++) d[i] = s[i];
	for (; i < n; i++) d[i] = 0;
	return d;
}

void abort(void) { __builtin_trap(); }
void exit(int c) {
	(void)c;
	__builtin_trap();
}

// stdio: tree-sitter only writes for logging and debug graphs, which the
// shim never enables.
FILE *stderr, *stdout;
int fprintf(FILE *f, const char *fmt, ...) { (void)f; (void)fmt; return 0; }
int printf(const char *fmt, ...) { (void)fmt; return 0; }
int vsnprintf(char *b, size_t n, const char *fmt, va_list ap) {
	(void)fmt;
	(void)ap;
	if (n) b[0] = 0;
	return 0;
}
int snprintf(char *b, size_t n, const char *fmt, ...) {
	(void)fmt;
	if (n) b[0] = 0;
	return 0;
}
int fputc(int c, FILE *f) { (void)f; return c; }
int fputs(const char *s, FILE *f) { (void)s; (void)f; return 0; }
FILE *fdopen(int fd, const char *m) { (void)fd; (void)m; return NULL; }
int fclose(FILE *f) { (void)f; return 0; }
int dup(int fd) { return fd; }

// No clock: parse timeouts are not used.
int clock_gettime(clockid_t c, struct timespec *t) {
	(void)c;
	t->tv_sec = 0;
	t->tv_nsec = 0;
	return 0;
}
clock_t clock(void) { return 0; }

int isprint(int c) { return c >= 0x20 && c < 0x7f; }
int isspace(int c) { return c == ' ' || (c >= '\t' && c <= '\r'); }
int isdigit(int c) { return c >= '0' && c <= '9'; }
int isalpha(int c) { return (c | 32) >= 'a' && (c | 32) <= 'z'; }
int isalnum(int c) { return isalpha(c) || isdigit(c); }
int isupper(int c) { return c >= 'A' && c <= 'Z'; }
int islower(int c) { return c >= 'a' && c <= 'z'; }
int tolower(int c) { return isupper(c) ? c | 32 : c; }
int toupper(int c) { return islower(c) ? c & ~32 : c; }

// Wide classification is exact for ASCII. Every non-ASCII code point other
// than Unicode spaces counts as a letter, so identifiers in any script lex as
// identifiers (the grammars' own lexers carry the precise Unicode tables).
static int uspace(wint_t c) {
	return c == 0x85 || c == 0xa0 || c == 0x1680 || (c >= 0x2000 && c <= 0x200a) || c == 0x2028 || c == 0x2029 ||
	       c == 0x202f || c == 0x205f || c == 0x3000 || c == 0xfeff;
}
int iswspace(wint_t c) { return c < 128 ? isspace((int)c) : uspace(c); }
int iswalpha(wint_t c) { return c < 128 ? isalpha((int)c) : !uspace(c); }
int iswdigit(wint_t c) { return isdigit((int)c); }
int iswalnum(wint_t c) { return c < 128 ? isalnum((int)c) : !uspace(c); }
int iswupper(wint_t c) { return isupper((int)c); }
int iswlower(wint_t c) { return islower((int)c); }
wint_t towlower(wint_t c) { return c < 128 ? (wint_t)tolower((int)c) : c; }
wint_t towupper(wint_t c) { return c < 128 ? (wint_t)toupper((int)c) : c; }

// Heapsort: no recursion, no allocation.
static void swapb(char *a, char *b, size_t n) {
	while (n--) {
		char t = *a;
		*a++ = *b;
		*b++ = t;
	}
}
static void sift(char *b, size_t root, size_t n, size_t sz, int (*cmp)(const void *, const void *)) {
	for (;;) {
		size_t child = 2 * root + 1;
		if (child >= n) return;
		if (child + 1 < n && cmp(b + child * sz, b + (child + 1) * sz) < 0) child++;
		if (cmp(b + root * sz, b + child * sz) >= 0) return;
		swapb(b + root * sz, b + child * sz, sz);
		root = child;
	}
}
void qsort(void *base, size_t n, size_t sz, int (*cmp)(const void *, const void *)) {
	char *b = base;
	if (n < 2) return;
	for (size_t i = n / 2; i-- > 0;) sift(b, i, n, sz, cmp);
	for (size_t end = n - 1; end > 0; end--) {
		swapb(b, b + end * sz, sz);
		sift(b, 0, end, sz, cmp);
	}
}
