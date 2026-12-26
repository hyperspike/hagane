package server

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/store/db"
)

// TestAuthCacheDrops: what each notice drops, that an answer read before
// a drop isn't kept, and that a credential isn't kept past valid_until.
func TestAuthCacheDrops(t *testing.T) {
	t.Parallel()
	now := time.Now()
	human, agent, other := uuid.New(), uuid.New(), uuid.New()
	org := uuid.New()
	hc, ac, oc := uuid.New(), uuid.New(), uuid.New()
	rows := map[string]db.AuthenticateRow{
		"human": {CredentialID: hc, PrincipalID: human, ValidUntil: time.Unix(0, 0)},
		"agent": {CredentialID: ac, PrincipalID: agent, OnBehalfOf: human, ValidUntil: time.Unix(0, 0)},
		"other": {CredentialID: oc, PrincipalID: other, ValidUntil: time.Unix(0, 0)},
	}
	r1, r2 := db.GetRepoRow{ID: uuid.New(), OrgID: org}, db.GetRepoRow{ID: uuid.New(), OrgID: uuid.New()}
	fill := func(c *authCache) {
		gen, ok := c.begin()
		if !ok {
			t.Fatal("not live")
		}
		for k, r := range rows {
			c.putCred(gen, []byte(k), r, now)
		}
		c.putRepo(gen, r1, now)
		c.putRepo(gen, r2, now)
	}
	kept := func(c *authCache) (creds []string, repos []uuid.UUID) {
		for _, k := range []string{"human", "agent", "other"} {
			if _, ok := c.cred([]byte(k), now); ok {
				creds = append(creds, k)
			}
		}
		for _, r := range []db.GetRepoRow{r1, r2} {
			if _, ok := c.repo(r.ID, now); ok {
				repos = append(repos, r.ID)
			}
		}
		return creds, repos
	}
	for _, tc := range []struct {
		payload string
		creds   []string
		repos   int
	}{
		{"c:" + ac.String(), []string{"human", "other"}, 2},
		{"p:" + human.String(), []string{"other"}, 2}, // its agent's too
		{"p:" + agent.String(), []string{"human", "other"}, 2},
		{"*", nil, 2},
		{"r:" + r1.ID.String(), []string{"human", "agent", "other"}, 1},
		{"o:" + org.String(), []string{"human", "agent", "other"}, 1},
		{"x:" + org.String(), nil, 0},
		{"c:garbled", nil, 0},
	} {
		c := newAuthCache()
		c.live.Store(true)
		fill(c)
		c.drop(tc.payload)
		creds, repos := kept(c)
		if len(creds) != len(tc.creds) || len(repos) != tc.repos {
			t.Errorf("%s: kept %v and %d repos, want %v and %d", tc.payload, creds, len(repos), tc.creds, tc.repos)
			continue
		}
		for i := range creds {
			if creds[i] != tc.creds[i] {
				t.Errorf("%s: kept %v, want %v", tc.payload, creds, tc.creds)
			}
		}
	}

	c := newAuthCache()
	if _, ok := c.begin(); ok {
		t.Fatal("live before the listener")
	}
	c.live.Store(true)
	gen, _ := c.begin()
	c.drop("r:" + uuid.NewString())
	c.putCred(gen, []byte("human"), rows["human"], now)
	if _, ok := c.cred([]byte("human"), now); ok {
		t.Fatal("kept an answer read before a drop")
	}

	gen, _ = c.begin()
	expiring := rows["human"]
	expiring.ValidUntil = now.Add(5 * time.Second)
	c.putCred(gen, []byte("human"), expiring, now)
	if _, ok := c.cred([]byte("human"), now.Add(4*time.Second)); !ok {
		t.Fatal("not kept while valid")
	}
	if _, ok := c.cred([]byte("human"), now.Add(5*time.Second)); ok {
		t.Fatal("kept past valid_until")
	}
	c.putCred(gen, []byte("other"), rows["other"], now)
	if _, ok := c.cred([]byte("other"), now.Add(authTTL)); ok {
		t.Fatal("kept past the TTL")
	}

	// A store doesn't undo a concurrent miss's touch.
	gen, _ = c.begin()
	c.putCred(gen, []byte("touched"), rows["other"], now)
	c.touched([]byte("touched"), now.Add(time.Minute))
	c.putCred(gen, []byte("touched"), rows["other"], now)
	if r, _ := c.cred([]byte("touched"), now); !r.LastUsedAt.Equal(now.Add(time.Minute)) {
		t.Fatalf("a store undid a touch: %v", r.LastUsedAt)
	}
	// Evicted entries leave the index.
	c.drop("c:" + oc.String())
	if c.byCred[oc] != nil || c.byPrincipal[other] != nil {
		t.Fatalf("index left after the drop: %v %v", c.byCred, c.byPrincipal)
	}

	c.live.Store(false)
	if _, ok := c.cred([]byte("other"), now); ok {
		t.Fatal("used while not live")
	}
}
