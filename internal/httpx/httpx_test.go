package httpx

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestWriteErrorLogsReasonAndTraceButReturnsOnlyMessage(t *testing.T) {
	var logBuf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(prev)

	userID := uuid.New()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/sync", nil)
	req = req.WithContext(WithUserID(req.Context(), userID))
	rr := httptest.NewRecorder()

	WriteError(rr, req, http.StatusInternalServerError, "synchronization failed", errors.New("db connection refused"))

	if rr.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d", rr.Code)
	}

	var resp map[string]string
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("invalid json response: %v", err)
	}
	if len(resp) != 1 || resp["error"] != "synchronization failed" {
		t.Fatalf("unexpected client response: %+v", resp)
	}

	var logEntry map[string]any
	if err := json.Unmarshal(logBuf.Bytes(), &logEntry); err != nil {
		t.Fatalf("invalid json log: %v (raw: %s)", err, logBuf.String())
	}
	if logEntry["reason"] != "db connection refused" {
		t.Fatalf("expected reason in log, got %v", logEntry["reason"])
	}
	trace, _ := logEntry["trace"].(string)
	if !strings.Contains(trace, "TestWriteErrorLogsReasonAndTraceButReturnsOnlyMessage") {
		t.Fatalf("expected caller in trace, got %q", trace)
	}
	if logEntry["user_id"] != userID.String() {
		t.Fatalf("expected user_id %s in log, got %v", userID, logEntry["user_id"])
	}
}

func TestRecovererLogsPanicAndReturnsClean500(t *testing.T) {
	var logBuf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(prev)

	handler := Recoverer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("unexpected nil pointer")
	}))

	req := httptest.NewRequest(http.MethodGet, "/boom", nil)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	if rr.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d", rr.Code)
	}

	var resp map[string]string
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("invalid json response: %v", err)
	}
	if resp["error"] != "internal server error" {
		t.Fatalf("unexpected client error message: %+v", resp)
	}

	var logEntry map[string]any
	if err := json.Unmarshal(logBuf.Bytes(), &logEntry); err != nil {
		t.Fatalf("invalid json log: %v", err)
	}
	reason, _ := logEntry["reason"].(string)
	if !strings.Contains(reason, "unexpected nil pointer") {
		t.Fatalf("expected panic reason in log, got %q", reason)
	}
	trace, _ := logEntry["trace"].(string)
	if trace == "" {
		t.Fatal("expected stack trace in panic log")
	}
}
