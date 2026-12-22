#ifndef AST_H
#define AST_H

/* A node of the expression tree. */
struct node {
	int op;
	double value;
	struct node *left, *right;
};

struct node *node_num(double v);
struct node *node_op(int op, struct node *l, struct node *r);
double node_eval(struct node *n);
void node_free(struct node *n);

#endif
