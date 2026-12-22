%{
#include <stdlib.h>
#include "ast.h"
#include "calc.tab.h"

static int depth;
%}

%option noyywrap
%x COMMENT

DIGIT    [0-9]
/* A decimal number with an optional fraction. */
NUM      {DIGIT}+("."{DIGIT}+)?

%%
	int count = 0;

"/*"            { BEGIN COMMENT; depth++; }
<COMMENT>{
	"*/"        { BEGIN(INITIAL); depth--; }
	[^*\n]+     /* skip */
	\n          count++;
}
{NUM}           { yylval.num = atof(yytext); return NUMBER; }
"+"             return PLUS;
"-"             |
"–"             return MINUS;
[ \t]+          ;
.|\n            return yytext[0];
<<EOF>>         { return END; }

%%

int scan_depth(void) { return depth; }
