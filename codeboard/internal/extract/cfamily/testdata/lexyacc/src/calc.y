%{
#include <stdio.h>
#include "ast.h"

int yylex(void);
static void yyerror(const char *msg);
%}

%code requires {
struct node;
}

%union {
	double num;
	struct node *tree;
}

/* A number literal. */
%token <num> NUMBER "number"
%token PLUS "+" MINUS
%token END 0
%left PLUS MINUS
%left '*'
%type <tree> expr term

%destructor { node_free($$); } <tree>

%start input

%%

/* A whole input: lines of expressions. */
input
	: %empty
	| input line
	;

line: expr '\n' { printf("%g\n", node_eval($1)); node_free($1); }
    | error '\n' { yyerrok; }
    ;

expr[result]
	: expr[l] "+" term { $result = node_op(PLUS, $l, $3); }
	| expr MINUS term  { $$ = node_op(MINUS, $1, $3); }
	| term
	;

term: term '*' NUMBER { $$ = node_op('*', $1, node_num($3)); }
    | NUMBER          { $<tree>$ = node_num($<num>1); }
    | '(' expr ')'    { $$ = $2; }
    ;

%%

static void yyerror(const char *msg) {
	fprintf(stderr, "%s\n", msg);
}
