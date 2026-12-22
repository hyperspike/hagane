#pragma once
#include <stdint.h>
#define le16toh(x) ((uint16_t)(x))
#define be16toh(x) __builtin_bswap16(x)
#define htole16(x) ((uint16_t)(x))
#define htobe16(x) __builtin_bswap16(x)
#define le32toh(x) ((uint32_t)(x))
#define be32toh(x) __builtin_bswap32(x)
