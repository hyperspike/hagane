#include "widget.h"

int widget_open(const char *path) { return path ? 3 : -1; }

void widget_close(int fd) { (void)fd; }
