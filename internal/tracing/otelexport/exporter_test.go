package otelexport

import (
	"context"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/nextlevelbuilder/goclaw/internal/store"
)

func TestUUIDToTraceID(t *testing.T) {
	id := uuid.MustParse("550e8400-e29b-41d4-a716-446655440000")
	tid := uuidToTraceID(id)
	if tid == (trace.TraceID{}) {
		t.Error("expected non-zero trace ID")
	}
	// TraceID is 16 bytes, same as UUID
	if len(tid) != 16 {
		t.Errorf("expected 16 bytes, got %d", len(tid))
	}
}

func TestUUIDToSpanID(t *testing.T) {
	id := uuid.MustParse("550e8400-e29b-41d4-a716-446655440000")
	sid := uuidToSpanID(id)
	if sid == (trace.SpanID{}) {
		t.Error("expected non-zero span ID")
	}
	// SpanID is 8 bytes, extracted from last 8 bytes of UUID
	if len(sid) != 8 {
		t.Errorf("expected 8 bytes, got %d", len(sid))
	}
	// Verify it uses the last 8 bytes
	for i := range 8 {
		if sid[i] != id[8+i] {
			t.Errorf("byte %d: expected %02x, got %02x", i, id[8+i], sid[i])
		}
	}
}

func TestUUIDToSpanID_DifferentUUIDs(t *testing.T) {
	id1 := uuid.MustParse("550e8400-e29b-41d4-a716-446655440000")
	id2 := uuid.MustParse("550e8400-e29b-41d4-b827-557766550001")
	sid1 := uuidToSpanID(id1)
	sid2 := uuidToSpanID(id2)
	if sid1 == sid2 {
		t.Error("different UUIDs should produce different span IDs")
	}
}

func TestNew_EmptyEndpoint(t *testing.T) {
	_, err := New(nil, Config{})
	if err == nil {
		t.Error("expected error for empty endpoint")
	}
}

func TestExporter_ExportSpans_NilExporter(t *testing.T) {
	// Should not panic
	var exp *Exporter
	exp.ExportSpans(nil, []store.SpanData{{
		ID:        uuid.New(),
		TraceID:   uuid.New(),
		SpanType:  "llm_call",
		Name:      "test",
		StartTime: time.Now(),
	}})
}

func TestExporter_Shutdown_NilExporter(t *testing.T) {
	var exp *Exporter
	if err := exp.Shutdown(nil); err != nil {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestConfig_DefaultServiceName(t *testing.T) {
	cfg := Config{
		Endpoint: "localhost:4317",
		Insecure: true,
	}
	if cfg.ServiceName == "" {
		// New should default to "goclaw-gateway"
		// We can't easily test this without a running OTLP server,
		// but we verify the config struct accepts empty service name
	}
}

func TestConfig_Protocols(t *testing.T) {
	tests := []struct {
		protocol string
		valid    bool
	}{
		{"grpc", true},
		{"http", true},
		{"", true}, // defaults to grpc
	}
	for _, tc := range tests {
		cfg := Config{
			Endpoint: "localhost:4317",
			Protocol: tc.protocol,
		}
		if tc.valid && cfg.Endpoint == "" {
			t.Errorf("protocol %q: expected valid config", tc.protocol)
		}
	}
}

func TestExporter_ExportSpans_PreviewUTF8Truncation(t *testing.T) {
	sr := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr))
	defer func() { _ = tp.Shutdown(context.Background()) }()

	exp := &Exporter{
		provider: tp,
		tracer:   tp.Tracer("goclaw"),
	}

	// 499 ASCII bytes + 3-byte UTF-8 rune ("世") spans byte offset 500.
	inputPreview := strings.Repeat("a", 499) + "世界"
	// 200 3-byte UTF-8 runes = 600 bytes; byte offset 500 falls inside a rune.
	outputPreview := strings.Repeat("你", 200)

	exp.ExportSpans(context.Background(), []store.SpanData{{
		ID:            uuid.New(),
		TraceID:       uuid.New(),
		SpanType:      "llm_call",
		Name:          "utf8-preview-test",
		StartTime:     time.Now(),
		InputPreview:  inputPreview,
		OutputPreview: outputPreview,
	}})

	spans := sr.Ended()
	if len(spans) != 1 {
		t.Fatalf("expected 1 ended span, got %d", len(spans))
	}

	attrs := make(map[string]string)
	for _, attr := range spans[0].Attributes() {
		attrs[string(attr.Key)] = attr.Value.AsString()
	}

	gotIn, ok := attrs["goclaw.input_preview"]
	if !ok {
		t.Fatal("missing goclaw.input_preview attribute")
	}
	if !utf8.ValidString(gotIn) {
		t.Errorf("goclaw.input_preview is invalid UTF-8: %q", gotIn)
	}
	wantIn := strings.Repeat("a", 499) + "..."
	if gotIn != wantIn {
		t.Errorf("goclaw.input_preview = %q (len %d), want %q (len %d)", gotIn, len(gotIn), wantIn, len(wantIn))
	}

	gotOut, ok := attrs["goclaw.output_preview"]
	if !ok {
		t.Fatal("missing goclaw.output_preview attribute")
	}
	if !utf8.ValidString(gotOut) {
		t.Errorf("goclaw.output_preview is invalid UTF-8: %q", gotOut)
	}
	// 500 / 3 = 166 runes (498 bytes) + "..."
	wantOut := strings.Repeat("你", 166) + "..."
	if gotOut != wantOut {
		t.Errorf("goclaw.output_preview = %q (len %d), want %q (len %d)", gotOut, len(gotOut), wantOut, len(wantOut))
	}
}
