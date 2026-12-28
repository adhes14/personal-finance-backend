package httpx

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"runtime"
	"runtime/debug"
	"strings"
	"time"

	"github.com/go-chi/chi/v5/middleware"
	"github.com/google/uuid"
)

type contextKey string

const userIDContextKey contextKey = "httpx_user_id"

// WithUserID stores the authenticated user ID in context so HTTP error logs include it.
func WithUserID(ctx context.Context, userID uuid.UUID) context.Context {
	return context.WithValue(ctx, userIDContextKey, userID)
}

// UserIDFromContext retrieves the authenticated user ID stored in context.
func UserIDFromContext(ctx context.Context) (uuid.UUID, bool) {
	id, ok := ctx.Value(userIDContextKey).(uuid.UUID)
	return id, ok
}

// WriteJSON serializes payload as JSON with the given HTTP status code.
func WriteJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

// WriteError logs the detailed reason and stack trace server-side (via slog)
// and sends only a clean error message to the client.
func WriteError(w http.ResponseWriter, r *http.Request, status int, clientMessage string, err error) {
	reason := clientMessage
	if err != nil {
		reason = err.Error()
	}

	attrs := []any{
		"status", status,
		"client_message", clientMessage,
		"reason", reason,
		"trace", captureStackTrace(2),
	}
	if r != nil {
		attrs = append(attrs,
			"request_id", middleware.GetReqID(r.Context()),
			"method", r.Method,
			"path", r.URL.Path,
		)
		if userID, ok := UserIDFromContext(r.Context()); ok {
			attrs = append(attrs, "user_id", userID.String())
		}
	}

	if status >= http.StatusInternalServerError {
		slog.Error("http request error", attrs...)
	} else {
		slog.Warn("http request error", attrs...)
	}

	WriteJSON(w, status, map[string]string{"error": clientMessage})
}

// RequestLogger logs structured JSON metadata for every completed HTTP request.
func RequestLogger(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)

		next.ServeHTTP(ww, r)

		status := ww.Status()
		if status == 0 {
			status = http.StatusOK
		}

		attrs := []any{
			"request_id", middleware.GetReqID(r.Context()),
			"method", r.Method,
			"path", r.URL.Path,
			"status", status,
			"duration_ms", time.Since(start).Milliseconds(),
			"bytes", ww.BytesWritten(),
			"remote_ip", r.RemoteAddr,
		}
		if userID, ok := UserIDFromContext(r.Context()); ok {
			attrs = append(attrs, "user_id", userID.String())
		}

		slog.Info("http request", attrs...)
	})
}

// Recoverer catches panics, logs the reason and full stack trace via slog,
// and responds with a clean 500 JSON error payload.
func Recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				if rec == http.ErrAbortHandler {
					panic(rec)
				}

				attrs := []any{
					"request_id", middleware.GetReqID(r.Context()),
					"method", r.Method,
					"path", r.URL.Path,
					"status", http.StatusInternalServerError,
					"client_message", "internal server error",
					"reason", fmt.Sprintf("panic: %v", rec),
					"trace", string(debug.Stack()),
				}
				if userID, ok := UserIDFromContext(r.Context()); ok {
					attrs = append(attrs, "user_id", userID.String())
				}

				slog.Error("panic recovered", attrs...)
				WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
			}
		}()

		next.ServeHTTP(w, r)
	})
}

func captureStackTrace(skip int) string {
	const maxFrames = 32
	pcs := make([]uintptr, maxFrames)
	n := runtime.Callers(skip+1, pcs)
	if n == 0 {
		return ""
	}

	frames := runtime.CallersFrames(pcs[:n])
	var b strings.Builder
	for {
		frame, more := frames.Next()
		if frame.Function != "" {
			fmt.Fprintf(&b, "%s (%s:%d)\n", frame.Function, frame.File, frame.Line)
		}
		if !more {
			break
		}
	}
	return strings.TrimSpace(b.String())
}
