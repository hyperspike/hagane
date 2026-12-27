package slack

import (
	"strconv"
	"testing"
	"time"
)

func TestVerify(t *testing.T) {
	t.Parallel()
	a := App{SigningSecret: "8f742231b10e8888abcd99yyyzzz85a5"}
	now := time.Unix(1531420618, 0)
	body := []byte("token=x&team_id=T1&command=%2Fhagane&text=help")
	ts := strconv.FormatInt(now.Unix(), 10)
	if err := a.Verify(ts, Sign(a.SigningSecret, ts, body), body, now); err != nil {
		t.Fatal(err)
	}
	if a.Verify(ts, Sign("other", ts, body), body, now) == nil {
		t.Error("another secret's signature passed")
	}
	if a.Verify(ts, Sign(a.SigningSecret, ts, body), body, now.Add(6*time.Minute)) == nil {
		t.Error("an old request passed")
	}
}
