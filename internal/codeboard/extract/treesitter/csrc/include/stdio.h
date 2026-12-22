#pragma once
#include <stddef.h>
#include <stdarg.h>
typedef struct FILE FILE;
extern FILE *stderr; extern FILE *stdout;
int fprintf(FILE *, const char *, ...); int snprintf(char *, size_t, const char *, ...);
int vsnprintf(char *, size_t, const char *, va_list); int fputc(int, FILE *); int fputs(const char *, FILE *);
FILE *fdopen(int, const char *); int fclose(FILE *); int printf(const char *, ...);
