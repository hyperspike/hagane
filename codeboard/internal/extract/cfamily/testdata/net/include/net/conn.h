#ifndef NET_CONN_H
#define NET_CONN_H

#define CONN_MAX 16
#define CONN_FD(c) conn_fd_of(c)

struct conn_ops {
    int (*close)(struct conn *c);
};

/* A connection. */
struct conn {
    int fd;
    struct conn_ops *ops;
    struct {
        int retries;
    };
};

typedef struct conn conn;
typedef struct { int code; } conn_err;

enum conn_state { CONN_IDLE, CONN_BUSY };

/** Opens a connection. */
int conn_open(struct conn *c, int port);
int conn_fd_of(const struct conn *c);
extern int conn_count;

static inline int conn_ok(const struct conn *c) { return c->fd >= 0; }

#endif
