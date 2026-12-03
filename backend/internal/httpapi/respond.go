package httpapi

import (
	"encoding/json"
	"log/slog"
	"net/http"
)

type apiError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Field   string `json:"field,omitempty"`
}

type envelope struct {
	Data  any       `json:"data"`
	Error *apiError `json:"error"`
	Meta  any       `json:"meta"`
}

func writeJSON(w http.ResponseWriter, status int, env envelope) {
	if env.Meta == nil {
		env.Meta = map[string]any{}
	}
	body, err := json.Marshal(env)
	if err != nil {
		slog.Error("encode response", "err", err)
		status = http.StatusInternalServerError
		body = []byte(`{"data":null,"error":{"code":"internal","message":"internal error"},"meta":{}}`)
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if _, err := w.Write(body); err != nil {
		slog.Debug("write response", "err", err)
	}
}

func respondOK(w http.ResponseWriter, data any, meta any) {
	writeJSON(w, http.StatusOK, envelope{Data: data, Meta: meta})
}

func respondError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, envelope{Error: &apiError{Code: code, Message: message}})
}

func invalidParam(w http.ResponseWriter, param, why string) {
	respondError(w, http.StatusBadRequest, "invalid_param", param+": "+why)
}

func notFound(w http.ResponseWriter, what string) {
	respondError(w, http.StatusNotFound, "not_found", what+" not found")
}

// internalError logs the real error and returns a generic 500.
func internalError(w http.ResponseWriter, r *http.Request, err error) {
	slog.Error("request failed", "method", r.Method, "path", r.URL.Path, "err", err)
	respondError(w, http.StatusInternalServerError, "internal", "internal error")
}

func internalLog(r *http.Request, msg string, err error) {
	slog.Warn(msg, "path", r.URL.Path, "err", err)
}
