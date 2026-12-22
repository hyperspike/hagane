#include "../include/net/conn.h"
#include "net/api.h"

int main(void) {
    struct conn c;
    conn_open(&c, 80);
    undeclared_fn();
    net_version();
    return 0;
}

void configure(void) { setenv("NET_MODE", "fast", 1); }
