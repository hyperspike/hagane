package server

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
)

// Problem is an RFC 9457 error. Handlers and middleware return it as an
// error; the strict server's error handlers write it.
type Problem struct {
	Status int
	Code   string
	Title  string
	Detail string
	Errors []FieldError
	SignIn string      // sso_required: where to sign in
	Header http.Header // extra response headers, such as WWW-Authenticate
}

// FieldError is one invalid field in a 400.
type FieldError struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

func (p *Problem) Error() string { return p.Code + ": " + p.Detail }

func problem(status int, code, detail string) *Problem {
	return &Problem{Status: status, Code: code, Title: http.StatusText(status), Detail: detail}
}

func notFound() *Problem {
	return problem(http.StatusNotFound, "not_found", "Not found, or not visible to you.")
}

func writeProblem(w http.ResponseWriter, r *http.Request, p *Problem) {
	body := map[string]any{
		"type":   "https://forge.example/problems/" + strings.ReplaceAll(p.Code, "_", "-"),
		"title":  p.Title,
		"status": p.Status,
		"detail": p.Detail,
		"code":   p.Code,
	}
	if id := r.Header.Get("X-Request-Id"); id != "" {
		body["instance"] = id
	}
	if len(p.Errors) > 0 {
		body["errors"] = p.Errors
	}
	if p.SignIn != "" {
		body["sign_in"] = p.SignIn
	}
	for k, v := range p.Header {
		w.Header()[k] = v
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(p.Status)
	_ = json.NewEncoder(w).Encode(body)
}

// responseError handles errors from handlers and strict middleware.
func responseError(w http.ResponseWriter, r *http.Request, err error) {
	var p *Problem
	if errors.As(err, &p) {
		writeProblem(w, r, p)
		return
	}
	var pend *approvalPending
	if errors.As(err, &pend) {
		writeApprovalPending(w, pend)
		return
	}
	writeProblem(w, r, internalError(err))
}

// internalError logs err and is a 500 that says nothing about it.
func internalError(err error) *Problem {
	slog.Error("internal error", "err", err)
	return problem(http.StatusInternalServerError, "internal", "Internal error.")
}

// requestError handles parameter binding and body decoding errors.
func requestError(w http.ResponseWriter, r *http.Request, err error) {
	writeProblem(w, r, problem(http.StatusBadRequest, "invalid_request", err.Error()))
}

// validationError turns openapi3filter's errors into a 400 with field errors.
func validationError(w http.ResponseWriter, r *http.Request, err error) {
	p := problem(http.StatusBadRequest, "invalid_request", "The request does not match the API description.")
	var me openapi3.MultiError
	errs := []error{err}
	if errors.As(err, &me) {
		errs = me
	}
	for _, e := range errs {
		var re *openapi3filter.RequestError
		var se *openapi3.SchemaError
		// A parameter's error wraps a SchemaError with an empty pointer, so the
		// parameter is matched first and names the field.
		switch {
		case errors.As(e, &re) && re.Parameter != nil:
			msg := re.Reason
			if errors.As(e, &se) {
				msg = se.Reason
			}
			p.Errors = append(p.Errors, FieldError{Field: re.Parameter.Name, Message: msg})
		case errors.As(e, &se):
			p.Errors = append(p.Errors, FieldError{Field: strings.Join(se.JSONPointer(), "."), Message: se.Reason})
		case errors.As(e, &re):
			p.Errors = append(p.Errors, FieldError{Field: "body", Message: re.Error()})
		default:
			p.Errors = append(p.Errors, FieldError{Field: "", Message: e.Error()})
		}
	}
	writeProblem(w, r, p)
}
