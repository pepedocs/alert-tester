package grafana

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestRangeQuery(t *testing.T) {
	at := time.Unix(1700000000, 0)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/ds/query" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer range-token" {
			t.Error("range request is missing its bearer token")
		}
		var request dsQueryRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		if len(request.Queries) != 1 {
			t.Errorf("expected one query, got %d", len(request.Queries))
			http.Error(w, "invalid query count", http.StatusBadRequest)
			return
		}
		q := request.Queries[0]
		if q.Expr != "up" || q.Datasource.UID != "prom" || request.To != "1700000000000" {
			t.Errorf("unexpected query: %+v", request)
		}
		if request.From != "1699999940000" || q.IntervalMs != 30000 || q.MaxDataPoints != 2 {
			t.Errorf("range query parameters changed: %+v", request)
		}
		fmt.Fprint(w, `{"results":{"A":{"frames":[{"schema":{"fields":[{"type":"time"},{"type":"number"}]},"data":{"values":[[1700000000000],[0]]}}]}}}`)
	}))
	defer server.Close()
	client := NewClient(server.URL, "range-token")
	result, _, err := client.RangeQuery("prom", "up", at.Add(-time.Minute), at, 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Series) != 1 || len(result.Series[0].Samples) != 1 || result.Series[0].Samples[0].Value != 0 {
		t.Fatalf("expected zero-valued sample, got %+v", result)
	}
}
