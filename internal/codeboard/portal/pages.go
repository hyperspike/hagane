package portal

import (
	"bytes"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"path"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/memory"
)

// page is the data every template receives.
type page struct {
	Title     string
	Base      string
	CSRF      string
	User      string
	Flash     string
	FlashKind string
	RequestID string
	Data      any
	// Scope context for the search box and navigation.
	ScopePath string
}

var flashes = map[string]string{
	"signedout": "You have been signed out.",
}

func (p *Portal) funcs() template.FuncMap {
	return template.FuncMap{
		"u": func(parts ...string) string { return p.base + strings.Join(parts, "") },
	}
}

func (p *Portal) parseTemplates() error {
	p.pages = map[string]*template.Template{}
	entries, err := fs.ReadDir(assets, "templates")
	if err != nil {
		return err
	}
	for _, e := range entries {
		name := e.Name()
		if name == "layout.html" {
			continue
		}
		t, err := template.New(name).Funcs(p.funcs()).ParseFS(assets, "templates/layout.html", "templates/"+name)
		if err != nil {
			return fmt.Errorf("template %s: %w", name, err)
		}
		p.pages[name] = t
	}
	return nil
}

func (p *Portal) static(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("file")
	if path.Base(name) != name || !strings.HasSuffix(name, ".css") {
		p.notFound(w, r)
		return
	}
	b, err := assets.ReadFile("static/" + name)
	if err != nil {
		p.notFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	_, _ = w.Write(b)
}

func (p *Portal) execute(w http.ResponseWriter, status int, name string, pg page) error {
	t, ok := p.pages[name]
	if !ok {
		return fmt.Errorf("no template %s", name)
	}
	var buf bytes.Buffer
	if err := t.ExecuteTemplate(&buf, "layout", pg); err != nil {
		return err
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
	return nil
}

// errorPage renders an error without any request-specific detail.
func (p *Portal) errorPage(w http.ResponseWriter, r *http.Request, status int, title, msg string) {
	pg := page{Title: title, Base: p.base, RequestID: memory.RequestID(r.Context()),
		Data: map[string]any{"Status": status, "Message": msg}}
	if err := p.execute(w, status, "error.html", pg); err != nil {
		http.Error(w, title, status)
	}
}

// notFound is the one page for everything the viewer cannot see: unknown
// paths, hidden scopes and hidden memory IDs are indistinguishable.
func (p *Portal) notFound(w http.ResponseWriter, r *http.Request) {
	p.errorPage(w, r, http.StatusNotFound, "Not found", "This page does not exist, or you do not have access to it.")
}

// fail maps a service error to a page. Messages never include identifiers or
// scope names from the failed lookup.
func (p *Portal) fail(w http.ResponseWriter, r *http.Request, err error) {
	var (
		conflict *memory.ConflictError
		valid    *memory.ValidationError
		secret   *memory.SecretError
	)
	switch {
	case errors.Is(err, memory.ErrNotFound):
		p.notFound(w, r)
	case errors.Is(err, memory.ErrForbidden), errors.Is(err, memory.ErrInherited), errors.Is(err, memory.ErrBrowserReviewRequired):
		p.errorPage(w, r, http.StatusForbidden, "Not allowed", "Your role does not allow this action here.")
	case errors.As(err, &conflict):
		p.errorPage(w, r, http.StatusConflict, "This memory changed",
			"Someone changed this memory after you opened it, so your action was not applied. Reload the memory, review the new revision, and try again.")
	case errors.Is(err, memory.ErrPromotionStale):
		p.errorPage(w, r, http.StatusConflict, "Request is stale",
			"The source memory changed or lost its approval since this request was submitted. Resubmit it from the source scope.")
	case errors.Is(err, memory.ErrPromotionClosed):
		p.errorPage(w, r, http.StatusConflict, "Request is closed", "This promotion request was already decided or withdrawn.")
	case errors.Is(err, memory.ErrNotActive):
		p.errorPage(w, r, http.StatusConflict, "Memory is not active", "This memory is archived or superseded.")
	case errors.As(err, &secret):
		p.errorPage(w, r, http.StatusUnprocessableEntity, "Possible secret detected", secret.Error())
	case errors.As(err, &valid):
		p.errorPage(w, r, http.StatusBadRequest, "Invalid input", valid.Error())
	case errors.Is(err, memory.ErrRateLimited):
		p.errorPage(w, r, http.StatusTooManyRequests, "Slow down", "Too many requests. Wait a moment and try again.")
	default:
		p.log.Error("portal request failed", "err", err, "path", r.URL.Path, "request_id", memory.RequestID(r.Context()))
		p.errorPage(w, r, http.StatusInternalServerError, "Something went wrong", "The request failed. Quote the request ID if you report it.")
	}
}
