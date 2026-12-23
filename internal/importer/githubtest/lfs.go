package githubtest

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

// lfs answers git-lfs's batch API, as git's password does.
func (s *Server) lfs(w http.ResponseWriter, r *http.Request, repo string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	user, tok, _ := r.BasicAuth()
	x := s.repo(repo)
	if x == nil || user != "x-access-token" || !s.may(tok, "contents", x) || r.Header.Get("Accept") != "application/vnd.git-lfs+json" {
		reply(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
		return
	}
	if x.LFS == nil {
		reply(w, http.StatusForbidden, map[string]string{"message": "Git LFS is disabled for this repository."})
		return
	}
	var in struct {
		Operation string `json:"operation"`
		Objects   []struct {
			OID  string `json:"oid"`
			Size int64  `json:"size"`
		} `json:"objects"`
	}
	if json.NewDecoder(r.Body).Decode(&in) != nil || in.Operation != "download" || len(in.Objects) > 100 {
		reply(w, http.StatusUnprocessableEntity, map[string]string{"message": "bad batch"})
		return
	}
	out := []any{}
	for _, o := range in.Objects {
		e := map[string]any{"oid": o.OID, "size": o.Size}
		if _, ok := x.LFS[o.OID]; ok {
			e["actions"] = map[string]any{"download": map[string]any{"href": s.storage.URL + "/" + x.FullName + "/" + o.OID + "?sig=s3cret",
				"header": map[string]string{"X-Signed": "yes"}}}
		} else {
			e["error"] = map[string]any{"code": 404, "message": "Object does not exist"}
		}
		out = append(out, e)
	}
	reply(w, http.StatusOK, map[string]any{"transfer": "basic", "objects": out})
}

// download is the storage server, another host: it wants the link's
// header, and must never be shown the credential.
func (s *Server) download(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	i := strings.LastIndex(r.URL.Path, "/")
	repo, oid := s.repo(strings.TrimPrefix(r.URL.Path[:i], "/")), r.URL.Path[i+1:]
	s.Downloads[oid]++
	n, instead, body := s.Downloads[oid], s.Download, repo.LFS[oid]
	s.mu.Unlock()
	switch {
	case r.Header.Get("Authorization") != "" || r.Header.Get("X-Signed") != "yes" || r.URL.Query().Get("sig") == "":
		w.WriteHeader(http.StatusBadRequest)
	case instead != nil && instead(w, oid, n):
	default:
		_, _ = io.WriteString(w, body)
	}
}
