package main

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func TestExtractMetricNames(t *testing.T) {
	for _, tc := range []struct {
		name    string
		queries []string
		want    []string
		err     string
	}{
		{
			name:    "functions filters ranges and duplicate clauses",
			queries: []string{`sum by (cluster) (rate(errors_total{job="api"}[5m])) / sum(rate(requests_total[5m])) > 0.01`, `errors_total offset 5m`},
			want:    []string{"errors_total", "requests_total"},
		},
		{
			name:    "recording rules and exact name matcher",
			queries: []string{`job:http_errors:rate5m + {__name__="custom_metric",job="api"}`},
			want:    []string{"job:http_errors:rate5m", "custom_metric"},
		},
		{
			name:    "subquery and strings are not metrics",
			queries: []string{`max_over_time(rate(requests_total[5m])[1h:1m]) + label_replace(errors_total, "dst", "fake_metric", "src", ".*")`},
			want:    []string{"requests_total", "errors_total"},
		},
		{name: "no selectors", queries: []string{`vector(1)`}},
		{name: "name pattern", queries: []string{`{__name__=~"http_.*"}`}, err: "requires an exact metric name"},
		{name: "unnamed selector", queries: []string{`{job="api"}`}, err: "requires an exact metric name"},
		{name: "invalid PromQL", queries: []string{`sum(`}, err: "not valid PromQL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var clauses []clause
			for _, q := range tc.queries {
				clauses = append(clauses, clause{query: q})
			}
			got, err := extractMetricNames(clauses)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("expected error containing %q, got %v", tc.err, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("names = %v, want %v", got, tc.want)
			}
		})
	}
}

func metricCheckCommand(t *testing.T, url string, flags ...string) (*cobra.Command, *bytes.Buffer) {
	t.Helper()
	cmd := newGrafanaCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true
	args := []string{
		"--grafana-url", url, "--datasource", "prom",
		"--from", "2025-05-01T00:00:00Z", "--to", "2025-05-01T00:01:00Z",
		"--cache-dir", t.TempDir(), "--no-progress",
	}
	cmd.SetArgs(append(args, flags...))
	return cmd, &out
}

func TestGrafanaMetricCheck(t *testing.T) {
	t.Setenv("ATEST_GRAFANA_BEARER_TOKEN", "env-token")
	for _, tc := range []struct {
		name      string
		flags     []string
		token     string
		inventory string
		found     bool
	}{
		{name: "environment token", token: "env-token", inventory: `["inactive_metric","another_metric"]`, found: true},
		{name: "explicit token", flags: []string{"--bearer-token", "flag-token"}, token: "flag-token", inventory: `["inactive_metric","another_metric"]`, found: true},
		{name: "empty inventory", token: "env-token", inventory: `[]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inventoryRequests, rangeRequests := 0, 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if got := r.Header.Get("Authorization"); got != "Bearer "+tc.token {
					t.Errorf("unexpected authorization: %q", got)
				}
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/api/datasources/uid/prom/resources/api/v1/label/__name__/values" && r.URL.RawQuery == "":
					inventoryRequests++
					if rangeRequests != 0 {
						t.Error("inventory must be checked before backtesting")
					}
					fmt.Fprintf(w, `{"status":"success","data":%s}`, tc.inventory)
				case r.Method == http.MethodPost && r.URL.Path == "/api/ds/query":
					rangeRequests++
					fmt.Fprint(w, `{"results":{"A":{"frames":[]}}}`)
				default:
					t.Errorf("unexpected request: %s %s", r.Method, r.URL)
					http.Error(w, "unexpected request", http.StatusBadRequest)
				}
			}))
			defer server.Close()

			flags := append([]string{"--check-metrics"}, tc.flags...)
			flags = append(flags,
				"-q", `rate(inactive_metric{job="api"}[5m]) / rate(missing_metric[5m]) + inactive_metric`,
				"--and", "-q", "another_metric",
			)
			cmd, out := metricCheckCommand(t, server.URL, flags...)
			if err := cmd.Execute(); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"inactive_metric", "missing_metric", "another_metric"} {
				status := "not found in datasource"
				if tc.found && name != "missing_metric" {
					status = "found in datasource"
				}
				line := fmt.Sprintf("  %s: %s\n", name, status)
				if strings.Count(out.String(), line) != 1 {
					t.Fatalf("expected one occurrence of %q, got:\n%s", line, out.String())
				}
			}
			if inventoryRequests != 1 || rangeRequests == 0 {
				t.Fatalf("expected one inventory request and continued backtesting, got %d inventory and %d range requests", inventoryRequests, rangeRequests)
			}
			if !strings.Contains(out.String(), "query complete:") {
				t.Fatalf("missing backtest output:\n%s", out.String())
			}
		})
	}
}

func TestGrafanaMetricCheckNoInventoryRequest(t *testing.T) {
	for _, tc := range []struct {
		name    string
		flags   []string
		message string
	}{
		{name: "disabled", flags: []string{"-q", "up"}},
		{name: "no selectors", flags: []string{"--check-metrics", "-q", "vector(1)"}, message: "no metric selectors in query"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rangeRequests := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/api/ds/query" {
					t.Errorf("unexpected inventory request: %s %s", r.Method, r.URL)
					http.Error(w, "unexpected request", http.StatusBadRequest)
					return
				}
				rangeRequests++
				fmt.Fprint(w, `{"results":{"A":{"frames":[]}}}`)
			}))
			defer server.Close()
			cmd, out := metricCheckCommand(t, server.URL, tc.flags...)
			if err := cmd.Execute(); err != nil {
				t.Fatal(err)
			}
			if rangeRequests == 0 {
				t.Fatal("expected normal backtesting")
			}
			if tc.message == "" {
				if strings.Contains(out.String(), "metric check:") {
					t.Fatalf("unexpected metric check output:\n%s", out.String())
				}
			} else if !strings.Contains(out.String(), tc.message) {
				t.Fatalf("missing message %q:\n%s", tc.message, out.String())
			}
		})
	}
}

func TestGrafanaMetricCheckInventoryFailure(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		err    string
	}{
		{name: "unauthorized", status: http.StatusUnauthorized, body: "unauthorized", err: "grafana returned 401"},
		{name: "API error", status: http.StatusOK, body: `{"status":"error","error":"datasource unavailable"}`, err: "datasource unavailable"},
		{name: "invalid JSON", status: http.StatusOK, body: "<html>error</html>", err: "parsing metric inventory"},
		{name: "missing list", status: http.StatusOK, body: `{"status":"success"}`, err: "missing its metric-name list"},
		{name: "null list", status: http.StatusOK, body: `{"status":"success","data":null}`, err: "missing its metric-name list"},
		{name: "partial inventory", status: http.StatusOK, body: `{"status":"success","data":["up"],"warnings":["partial response"]}`, err: "partial response"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requests := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				if r.Method != http.MethodGet || r.URL.Path != "/api/datasources/uid/prom/resources/api/v1/label/__name__/values" {
					t.Errorf("unexpected backtest request after inventory failure: %s %s", r.Method, r.URL)
				}
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer server.Close()
			cmd, out := metricCheckCommand(t, server.URL, "--check-metrics", "-q", "up + missing_metric + up")
			err := cmd.Execute()
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Fatalf("expected error containing %q, got %v", tc.err, err)
			}
			if want := "metric check:\n  up: check failed\n  missing_metric: check failed\n"; out.String() != want {
				t.Fatalf("expected failed checks, got %q", out.String())
			}
			if requests != 1 {
				t.Fatalf("expected one inventory request and no backtest, got %d requests", requests)
			}
		})
	}
}
