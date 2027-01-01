package elastic

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anuraghagawane/luma/internal/domain"
)

const fakeIndex = "log_test"

type fakeES struct {
	calls    atomic.Int32
	mu       sync.Mutex
	lastBody []byte
}

func (f *fakeES) body() []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lastBody
}

func newFakeES(t *testing.T, bulk http.HandlerFunc) (*LogRepo, *fakeES) {
	t.Helper()

	fake := &fakeES{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Elastic-Product", "Elasticsearch")

		switch {
		case r.Method == http.MethodHead && r.URL.Path == "/"+fakeIndex:
			w.WriteHeader(http.StatusOK)

		case r.Method == http.MethodPost && r.URL.Path == "/_bulk":
			fake.calls.Add(1)
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read bulk body: %v", err)
			}
			fake.mu.Lock()
			fake.lastBody = body
			fake.mu.Unlock()
			bulk(w, r)

		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	t.Cleanup(srv.Close)

	repo, err := NewLogRepo([]string{srv.URL}, fakeIndex)
	if err != nil {
		t.Fatalf("NewLogRepo() error = %v", err)
	}
	return repo, fake
}

func reply(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}
}

func testDocs(n int) []domain.Log {
	docs := make([]domain.Log, n)
	for i := range docs {
		docs[i] = domain.Log{
			EventID:   fmt.Sprintf("e%d", i+1),
			Tenant:    "tenant-a",
			Service:   "api",
			Host:      "host-1",
			LogLevel:  domain.ERROR,
			Message:   "msg",
			Timestamp: 1700000000,
		}
	}
	return docs
}

const (
	item201    = `{"index":{"_index":"log_test","_id":"x","status":201}}`
	item200    = `{"index":{"_index":"log_test","_id":"x","status":200}}`
	item429    = `{"index":{"_index":"log_test","_id":"x","status":429,"error":{"type":"es_rejected_execution_exception","reason":"rejected execution of coordinating operation"}}}`
	item400    = `{"index":{"_index":"log_test","_id":"x","status":400,"error":{"type":"mapper_parsing_exception","reason":"failed to parse field [timestamp]"}}}`
	itemCreate = `{"create":{"_index":"log_test","_id":"x","status":201}}`
)

func bulkResponse(items ...string) string {
	return `{"took":3,"errors":false,"items":[` + strings.Join(items, ",") + `]}`
}

func esError(status int, errType, reason string) string {
	return fmt.Sprintf(`{"error":{"type":%q,"reason":%q},"status":%d}`, errType, reason, status)
}

type itemOutcome int

const (
	ok itemOutcome = iota
	retryable
	permanent
)

func (o itemOutcome) String() string {
	return [...]string{"ok", "retryable", "permanent"}[o]
}

type wantItem struct {
	outcome itemOutcome
	code    int
	msg     string
}

func TestBulkIndex(t *testing.T) {
	tests := []struct {
		name      string
		docs      int          // number of valid docs from testDocs, used when input is nil
		input     []domain.Log // explicit input, for cases that need specific docs
		bulk      http.HandlerFunc
		wantCalls int32

		wantErr       bool
		wantRetryable bool

		wantItems []wantItem
	}{
		{
			name:      "all ok",
			docs:      3,
			bulk:      reply(http.StatusOK, bulkResponse(item201, item201, item200)),
			wantCalls: 1,
			wantItems: []wantItem{{outcome: ok}, {outcome: ok}, {outcome: ok}},
		},
		{
			name:      "mixed results land on the right positions",
			docs:      4,
			bulk:      reply(http.StatusOK, bulkResponse(item201, item429, item400, item201)),
			wantCalls: 1,
			wantItems: []wantItem{
				{outcome: ok},
				{outcome: retryable, code: 429, msg: "es_rejected_execution_exception: rejected execution of coordinating operation"},
				{outcome: permanent, code: 400, msg: "mapper_parsing_exception: failed to parse field [timestamp]"},
				{outcome: ok},
			},
		},
		{
			name:      "item for an unexpected operation is retryable",
			docs:      3,
			bulk:      reply(http.StatusOK, bulkResponse(item201, itemCreate, item201)),
			wantCalls: 1,
			wantItems: []wantItem{{outcome: ok}, {outcome: retryable, code: 0}, {outcome: ok}},
		},
		{
			name:          "fewer items than docs is a whole-request error",
			docs:          4,
			bulk:          reply(http.StatusOK, bulkResponse(item201, item201, item201)),
			wantCalls:     1,
			wantErr:       true,
			wantRetryable: true,
		},
		{
			name:          "whole request 400 is permanent",
			docs:          2,
			bulk:          reply(http.StatusBadRequest, esError(400, "illegal_argument_exception", "Malformed action/metadata line")),
			wantCalls:     1,
			wantErr:       true,
			wantRetryable: false,
		},
		{
			name:          "whole request 503 is retryable",
			docs:          2,
			bulk:          reply(http.StatusServiceUnavailable, esError(503, "unavailable_shards_exception", "primary shard is not active")),
			wantCalls:     1,
			wantErr:       true,
			wantRetryable: true,
		},
		{
			name: "all invalid docs send nothing",
			input: []domain.Log{
				{EventID: strings.Repeat("x", maxESIDBytes+1)},
				{EventID: strings.Repeat("y", maxESIDBytes+1)},
			},
			bulk:      reply(http.StatusOK, bulkResponse()),
			wantCalls: 0,
			wantItems: []wantItem{{outcome: permanent}, {outcome: permanent}},
		},
		{
			// Only e1 and e3 are sent, so ES replies with 2 items. Its 400 must
			// land on position 2 (e3), not position 1 (the doc we rejected).
			name: "invalid doc is skipped and ES results map to the right positions",
			input: []domain.Log{
				{EventID: "e1"},
				{EventID: strings.Repeat("x", maxESIDBytes+1)},
				{EventID: "e3"},
			},
			bulk:      reply(http.StatusOK, bulkResponse(item201, item400)),
			wantCalls: 1,
			wantItems: []wantItem{
				{outcome: ok},
				{outcome: permanent, code: 0}, // rejected by validateForIndex, never sent
				{outcome: permanent, code: 400, msg: "mapper_parsing_exception: failed to parse field [timestamp]"},
			},
		},
		{
			name:      "empty input sends nothing",
			docs:      0,
			bulk:      reply(http.StatusOK, bulkResponse()),
			wantCalls: 0,
			wantItems: []wantItem{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo, fake := newFakeES(t, tt.bulk)

			input := tt.input
			if input == nil {
				input = testDocs(tt.docs)
			}
			results, err := repo.BulkIndex(context.Background(), input)

			if got := fake.calls.Load(); got != tt.wantCalls {
				t.Errorf("_bulk calls = %d, want %d", got, tt.wantCalls)
			}

			if tt.wantErr {
				if err == nil {
					t.Fatalf("BulkIndex() error = nil, want an error")
				}
				if results != nil {
					t.Errorf("BulkIndex() results = %v, want nil on a whole-request error", results)
				}
				if got := domain.IsRetryable(err); got != tt.wantRetryable {
					t.Errorf("IsRetryable(%v) = %v, want %v", err, got, tt.wantRetryable)
				}
				return
			}

			if err != nil {
				t.Fatalf("BulkIndex() error = %v, want nil", err)
			}
			if len(results) != len(tt.wantItems) {
				t.Fatalf("len(results) = %d, want %d", len(results), len(tt.wantItems))
			}

			for i, want := range tt.wantItems {
				got := results[i]
				if got.Index != i {
					t.Errorf("results[%d].Index = %d, want %d", i, got.Index, i)
				}

				if want.outcome == ok {
					if got.Err != nil {
						t.Errorf("results[%d].Err = %v, want nil", i, got.Err)
					}
					continue
				}

				var le *domain.LogError
				if !errors.As(got.Err, &le) {
					t.Errorf("results[%d].Err = %T (%v), want *domain.LogError", i, got.Err, got.Err)
					continue
				}
				gotOutcome := permanent
				if domain.IsRetryable(got.Err) {
					gotOutcome = retryable
				}
				if gotOutcome != want.outcome {
					t.Errorf("results[%d] outcome = %v, want %v", i, gotOutcome, want.outcome)
				}
				if le.Code != want.code {
					t.Errorf("results[%d].Code = %d, want %d", i, le.Code, want.code)
				}
				if want.msg != "" && le.Message != want.msg {
					t.Errorf("results[%d].Message = %q, want %q", i, le.Message, want.msg)
				}
			}
		})
	}
}

func TestBulkIndexRequestBody(t *testing.T) {
	repo, fake := newFakeES(t, reply(http.StatusOK, bulkResponse(item201, item201, item201)))
	docs := testDocs(3)

	if _, err := repo.BulkIndex(context.Background(), docs); err != nil {
		t.Fatalf("BulkIndex() error = %v", err)
	}

	var lines [][]byte
	sc := bufio.NewScanner(bytes.NewReader(fake.body()))
	for sc.Scan() {
		if len(bytes.TrimSpace(sc.Bytes())) == 0 {
			continue
		}
		lines = append(lines, append([]byte(nil), sc.Bytes()...))
	}
	if len(lines) != 2*len(docs) {
		t.Fatalf("bulk body has %d lines, want %d:\n%s", len(lines), 2*len(docs), fake.body())
	}

	for i, doc := range docs {
		var action map[string]struct {
			Index string `json:"_index"`
			ID    string `json:"_id"`
		}
		if err := json.Unmarshal(lines[2*i], &action); err != nil {
			t.Fatalf("action line %d: %v: %s", i, err, lines[2*i])
		}
		op, found := action["index"]
		if !found {
			t.Fatalf("action line %d = %s, want an \"index\" operation", i, lines[2*i])
		}
		if op.ID != doc.EventID || op.Index != fakeIndex {
			t.Errorf("action %d = {_index: %q, _id: %q}, want {_index: %q, _id: %q}", i, op.Index, op.ID, fakeIndex, doc.EventID)
		}

		var got domain.Log
		if err := json.Unmarshal(lines[2*i+1], &got); err != nil {
			t.Fatalf("document line %d: %v: %s", i, err, lines[2*i+1])
		}
		if got != doc {
			t.Errorf("document %d = %+v, want %+v", i, got, doc)
		}
	}
}

func TestBulkIndexContextCancelled(t *testing.T) {
	slow := func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(2 * time.Second):
		case <-r.Context().Done(): // client gave up; let the server shut down
		}
		reply(http.StatusOK, bulkResponse(item201))(w, r)
	}
	repo, _ := newFakeES(t, slow)

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	start := time.Now()
	results, err := repo.BulkIndex(ctx, testDocs(1))
	elapsed := time.Since(start)

	if err == nil {
		t.Fatalf("BulkIndex() error = nil, want a context error")
	}
	if results != nil {
		t.Errorf("BulkIndex() results = %v, want nil", results)
	}
	if elapsed > time.Second {
		t.Errorf("BulkIndex() took %v, want it to return soon after the 100ms deadline", elapsed)
	}
}
