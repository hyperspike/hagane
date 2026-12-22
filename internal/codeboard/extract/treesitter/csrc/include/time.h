#pragma once
#include <stdint.h>
typedef long long time_t; typedef int clockid_t; typedef long clock_t;
struct timespec { time_t tv_sec; long tv_nsec; };
#define CLOCK_MONOTONIC 1
#define CLOCKS_PER_SEC 1000000
int clock_gettime(clockid_t, struct timespec *); clock_t clock(void);
