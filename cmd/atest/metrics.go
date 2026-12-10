package main

import (
	"context"
	"fmt"
	"io"

	"alert-tester/internal/grafana"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql/parser"
)

func extractMetricNames(clauses []clause) ([]string, error) {
	seen := make(map[string]bool)
	var names []string
	for i, cl := range clauses {
		expr, err := parsePromQL(cl.query)
		if err != nil {
			return nil, fmt.Errorf("clause %d: --query is not valid PromQL: %w", i+1, err)
		}
		for _, matchers := range parser.ExtractSelectors(expr) {
			name := ""
			for _, matcher := range matchers {
				if matcher.Name == labels.MetricName && matcher.Type == labels.MatchEqual {
					name = matcher.Value
					break
				}
			}
			if name == "" {
				return nil, fmt.Errorf("clause %d: --check-metrics requires an exact metric name in every selector; name patterns and unnamed selectors are unsupported", i+1)
			}
			if !seen[name] {
				seen[name] = true
				names = append(names, name)
			}
		}
	}
	return names, nil
}

func checkQueryMetrics(ctx context.Context, out io.Writer, client *grafana.Client, datasource string, clauses []clause) error {
	names, err := extractMetricNames(clauses)
	if err != nil {
		return err
	}
	fmt.Fprintln(out, "metric check:")
	if len(names) == 0 {
		fmt.Fprintln(out, "  no metric selectors in query")
		fmt.Fprintln(out)
		return nil
	}
	inventory, err := client.MetricNamesContext(ctx, datasource)
	if err != nil {
		for _, name := range names {
			fmt.Fprintf(out, "  %s: check failed\n", name)
		}
		return fmt.Errorf("fetching metric inventory: %w", err)
	}
	available := make(map[string]bool, len(inventory))
	for _, name := range inventory {
		available[name] = true
	}
	for _, name := range names {
		status := "not found in datasource"
		if available[name] {
			status = "found in datasource"
		}
		fmt.Fprintf(out, "  %s: %s\n", name, status)
	}
	fmt.Fprintln(out)
	return nil
}
