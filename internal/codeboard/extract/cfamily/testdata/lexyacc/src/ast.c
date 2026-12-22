#include <stdlib.h>
#include "ast.h"

struct node *node_num(double v) {
	struct node *n = calloc(1, sizeof *n);
	n->value = v;
	return n;
}

struct node *node_op(int op, struct node *l, struct node *r) {
	struct node *n = calloc(1, sizeof *n);
	n->op = op;
	n->left = l;
	n->right = r;
	return n;
}

double node_eval(struct node *n) { return n->value; }

void node_free(struct node *n) { free(n); }
