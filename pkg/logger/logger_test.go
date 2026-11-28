package logger

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func TestNew(t *testing.T) {
	tests := []struct {
		name    string
		config  Config
		wantErr bool
	}{
		{
			name: "json format info level",
			config: Config{
				Level:  "info",
				Format: "json",
			},
			wantErr: false,
		},
		{
			name: "console format debug level",
			config: Config{
				Level:  "debug",
				Format: "console",
			},
			wantErr: false,
		},
		{
			name: "invalid level defaults to info",
			config: Config{
				Level:  "invalid",
				Format: "json",
			},
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			logger, err := New(tt.config)
			if (err != nil) != tt.wantErr {
				t.Errorf("New() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if logger == nil && !tt.wantErr {
				t.Error("New() returned nil logger")
			}
		})
	}
}

func TestLogger_Info(t *testing.T) {
	buf := &bytes.Buffer{}
	logger, _ := New(Config{
		Level:  "info",
		Format: "json",
		Output: buf,
	})

	logger.Info("test message", map[string]any{
		"user_id": "123",
		"action":  "login",
	})

	var logEntry map[string]any
	if err := json.Unmarshal(buf.Bytes(), &logEntry); err != nil {
		t.Fatalf("failed to parse log output: %v", err)
	}

	if logEntry["message"] != "test message" {
		t.Errorf("expected message 'test message', got '%v'", logEntry["message"])
	}

	if logEntry["user_id"] != "123" {
		t.Errorf("expected user_id '123', got '%v'", logEntry["user_id"])
	}

	if logEntry["level"] != "info" {
		t.Errorf("expected level 'info', got '%v'", logEntry["level"])
	}
}

func TestLogger_Error(t *testing.T) {
	buf := &bytes.Buffer{}
	logger, _ := New(Config{
		Level:  "error",
		Format: "json",
		Output: buf,
	})

	testErr := errors.New("test error")
	logger.Error("operation failed", map[string]any{
		"error": testErr,
	})

	var logEntry map[string]any
	if err := json.Unmarshal(buf.Bytes(), &logEntry); err != nil {
		t.Fatalf("failed to parse log output: %v", err)
	}

	if logEntry["level"] != "error" {
		t.Errorf("expected level 'error', got '%v'", logEntry["level"])
	}

	if logEntry["message"] != "operation failed" {
		t.Errorf("expected message 'operation failed', got '%v'", logEntry["message"])
	}
}

func TestLogger_WithContext(t *testing.T) {
	buf := &bytes.Buffer{}
	logger, _ := New(Config{
		Level:  "info",
		Format: "json",
		Output: buf,
	})

	ctx := context.Background()
	ctx = context.WithValue(ctx, "request_id", "req-123")
	ctx = context.WithValue(ctx, "user_id", "user-456")

	contextLogger := logger.WithContext(ctx)
	contextLogger.Info("context test", nil)

	var logEntry map[string]any
	if err := json.Unmarshal(buf.Bytes(), &logEntry); err != nil {
		t.Fatalf("failed to parse log output: %v", err)
	}

	if logEntry["request_id"] != "req-123" {
		t.Errorf("expected request_id 'req-123', got '%v'", logEntry["request_id"])
	}

	if logEntry["user_id"] != "user-456" {
		t.Errorf("expected user_id 'user-456', got '%v'", logEntry["user_id"])
	}
}

func TestLogger_With(t *testing.T) {
	buf := &bytes.Buffer{}
	logger, _ := New(Config{
		Level:  "info",
		Format: "json",
		Output: buf,
	})

	serviceLogger := logger.With(map[string]any{
		"service": "payment",
		"version": "1.0",
	})

	serviceLogger.Info("service started", nil)

	var logEntry map[string]any
	if err := json.Unmarshal(buf.Bytes(), &logEntry); err != nil {
		t.Fatalf("failed to parse log output: %v", err)
	}

	if logEntry["service"] != "payment" {
		t.Errorf("expected service 'payment', got '%v'", logEntry["service"])
	}

	if logEntry["version"] != "1.0" {
		t.Errorf("expected version '1.0', got '%v'", logEntry["version"])
	}
}

func TestLogger_FieldTypes(t *testing.T) {
	buf := &bytes.Buffer{}
	logger, _ := New(Config{
		Level:  "info",
		Format: "json",
		Output: buf,
	})

	now := time.Now()
	duration := 5 * time.Second

	logger.Info("field types test", map[string]any{
		"string_field":   "test",
		"int_field":      42,
		"int64_field":    int64(9999),
		"float_field":    3.14,
		"bool_field":     true,
		"time_field":     now,
		"duration_field": duration,
	})

	var logEntry map[string]any
	if err := json.Unmarshal(buf.Bytes(), &logEntry); err != nil {
		t.Fatalf("failed to parse log output: %v", err)
	}

	if logEntry["string_field"] != "test" {
		t.Errorf("string field mismatch")
	}

	if logEntry["int_field"] != float64(42) {
		t.Errorf("int field mismatch")
	}

	if logEntry["bool_field"] != true {
		t.Errorf("bool field mismatch")
	}
}

func TestNewDefault(t *testing.T) {
	logger := NewDefault()
	if logger == nil {
		t.Error("NewDefault() returned nil")
	}

	// Should not panic
	logger.Info("test", nil)
	logger.Debug("test", nil)
	logger.Warn("test", nil)
}

func BenchmarkLogger_Info(b *testing.B) {
	buf := &bytes.Buffer{}
	logger, _ := New(Config{
		Level:  "info",
		Format: "json",
		Output: buf,
	})

	fields := map[string]any{
		"user_id":   "123",
		"action":    "payment",
		"amount":    1000,
		"timestamp": time.Now(),
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		logger.Info("benchmark test", fields)
	}
}
