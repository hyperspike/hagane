#include "net/conn.h"
#include "util.h"
#include <config.h>
#include <stdlib.h>

int conn_count = 0;

static int retry(struct conn *c);

// Opens c on port.
int conn_open(struct conn *c, int port) {
    int conn_count = port;  /* a local shadowing the global */
    // NOTE: retries are capped by CONN_MAX.
    if (!conn_ok(c)) {
        util_log("bad");
    }
    c->fd = CONN_FD(c) + conn_count;
    const char *h = getenv("NET_HOST");
    enum conn_state s = CONN_BUSY;
    c->ops->close(c);
    return retry(c) + s;
}

static int retry(struct conn *c) {
    return c->retries < CONN_MAX;
}

int conn_fd_of(const struct conn *c) { return c->fd; }

#if 0
int dead(void) { return util_log("x"), 0; }
#endif
