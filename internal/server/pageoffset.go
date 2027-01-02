package server

import (
	"math"
	"net/http"
)

// maxPageOffset is the furthest an offset cursor may point: the offset,
// plus a page and the one extra row a list reads to see whether another
// page follows, still fits a query's int32 OFFSET and LIMIT.
const maxPageOffset = math.MaxInt32 - 101

// pageOffset is pageOf for a list read with an int32 OFFSET. A cursor is
// the client's to send back, so one past maxPageOffset is refused like
// any other cursor this API didn't issue, rather than wrapping negative.
func pageOffset(cursor string) (int, error) {
	n, err := pageOf(cursor)
	if err != nil {
		return 0, err
	}
	if n > maxPageOffset {
		return 0, problem(http.StatusBadRequest, "invalid_cursor", "The cursor is not one this API issued.")
	}
	return n, nil
}

// int32Field is n for an int32 column, or an invalid error naming field
// when it doesn't fit: for a request's number the spec leaves unbounded.
func int32Field(field string, n int) (int32, error) {
	if n < math.MinInt32 || n > math.MaxInt32 {
		return 0, invalid(field, "a number from -2147483648 to 2147483647")
	}
	return int32(n), nil
}
