package command

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	outputfmt "github.com/AES-Services/metalhost-cli/internal/output"
	"github.com/AES-Services/metalhost-sdk/metalhost"
	"github.com/spf13/cobra"
)

func newMonitoringConfigCommand(opts *rootOptions) *cobra.Command {
	var target, keyFile string
	cmd := &cobra.Command{Use: "config", Short: "Print credential-free Grafana or Prometheus configuration", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		cc, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		endpoints, err := (metalhost.Config{Endpoint: cc.profile.Endpoint}).MonitoringEndpoints(cc.profile.Project)
		if err != nil {
			return err
		}
		quote := func(value string) string { raw, _ := json.Marshal(value); return string(raw) }
		switch target {
		case "grafana":
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "apiVersion: 1\ndatasources:\n  - name: Metalhost\n    type: prometheus\n    access: proxy\n    url: %s\n    jsonData:\n      httpMethod: POST\n      timeInterval: 30s\n      queryTimeout: 10s\n      prometheusType: Mimir\n      prometheusVersion: 3.2.1\n      manageAlerts: false\n      allowAsRecordingRulesTarget: false\n      disableRecordingRules: true\n      httpHeaderName1: Authorization\n    secureJsonData:\n      httpHeaderValue1: 'Bearer $METALHOST_METRICS_KEY'\n", quote(endpoints.Prometheus))
		case "prometheus":
			if strings.TrimSpace(keyFile) == "" {
				return errors.New("--credentials-file is required")
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "scrape_configs:\n  - job_name: metalhost\n    scrape_interval: 60s\n    scrape_timeout: 10s\n    honor_timestamps: true\n    authorization:\n      credentials_file: %s\n    http_sd_configs:\n      - url: %s\n        refresh_interval: 60s\n        authorization:\n          credentials_file: %s\n", quote(keyFile), quote(endpoints.ScrapeTargets), quote(keyFile))
		default:
			return errors.New("--target must be grafana or prometheus")
		}
		return err
	}}
	cmd.Flags().StringVar(&target, "target", "grafana", "grafana or prometheus")
	cmd.Flags().StringVar(&keyFile, "credentials-file", "/etc/prometheus/secrets/metalhost-metrics.key", "credential path on the Prometheus server (contents are never read)")
	return cmd
}

func newPromQLCommand(opts *rootOptions) *cobra.Command {
	var start, end, step string
	cmd := &cobra.Command{Use: "promql QUERY", Short: "Run a PromQL query on your project's metrics", Long: `Run a PromQL query on your project's metrics.

Without --start and --end the answer is the value now. With them it is one value for each --step in
between. Use -o json for the answer as Prometheus gives it.`, Example: examples(`
  metalhost monitoring promql 'sum(metalhost_vm_observed_running)'
  metalhost monitoring promql metalhost_vm_observed_running \
      --start 2026-01-01T00:00:00Z --end 2026-01-01T01:00:00Z --step 5m`), Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		cc, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		cfg, err := cc.sdkConfig()
		if err != nil {
			return err
		}
		endpoints, err := cfg.MonitoringEndpoints(cc.profile.Project)
		if err != nil {
			return err
		}
		values := url.Values{"query": {args[0]}}
		path := "/api/v1/query"
		if len(args[0]) == 0 || len(args[0]) > 32768 {
			return errors.New("query must contain 1–32768 bytes")
		}
		if start != "" || end != "" {
			from, fromErr := time.Parse(time.RFC3339, start)
			to, toErr := time.Parse(time.RFC3339, end)
			interval, stepErr := time.ParseDuration(step)
			if fromErr != nil || toErr != nil || stepErr != nil || !from.Before(to) || to.Sub(from) > 7*24*time.Hour || interval < 30*time.Second {
				return errors.New("range requires RFC3339 --start and --end within seven days and --step of at least 30s")
			}
			values.Set("start", strconv.FormatInt(from.Unix(), 10))
			values.Set("end", strconv.FormatInt(to.Unix(), 10))
			values.Set("step", strconv.FormatFloat(interval.Seconds(), 'f', -1, 64))
			path = "/api/v1/query_range"
		}
		ctx, cancel := context.WithTimeout(cmd.Context(), 15*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoints.Prometheus+path+"?"+values.Encode(), nil)
		if err != nil {
			return err
		}
		req.Header.Set("Accept", "application/json")
		client := *cfg.Client()
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		response, err := client.Do(req)
		if err != nil {
			// The error text would repeat the whole address with the query in it.
			var failed *url.Error
			if errors.As(err, &failed) {
				err = failed.Err
			}
			return &exitError{code: exitUnavailable, cause: err, message: fmt.Sprintf("the query was not answered: %v. Check your --endpoint and network, then retry", err)}
		}
		defer response.Body.Close()
		raw, err := io.ReadAll(io.LimitReader(response.Body, (4<<20)+1))
		if err != nil || len(raw) > 4<<20 {
			return errors.New("monitoring response incomplete or exceeds 4 MiB")
		}
		if response.StatusCode != http.StatusOK {
			return promQLFailure(response.StatusCode, raw)
		}
		if cc.tableFormat() {
			rows, err := promQLRows(raw)
			if err != nil {
				return err
			}
			if len(rows) == 0 {
				_, err := fmt.Fprintln(cmd.OutOrStdout(), "The query has no result.")
				return err
			}
			return outputfmt.WriteRows(cmd.OutOrStdout(), []string{"SERIES", "TIME(UTC)", "VALUE"}, rows, "")
		}
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil || body["status"] != "success" {
			return errors.New("monitoring query returned an invalid or unsuccessful response")
		}
		return outputfmt.Write(cmd.OutOrStdout(), cc.profile.Format, body)
	}}
	cmd.Flags().StringVar(&start, "start", "", "range start, RFC3339")
	cmd.Flags().StringVar(&end, "end", "", "range end, RFC3339")
	cmd.Flags().StringVar(&step, "step", "30s", "range step, minimum 30s")
	return cmd
}

// promQLFailure says why a query was refused. The answer of a mistyped query names the mistake.
func promQLFailure(status int, raw []byte) error {
	code, reason := exitGeneric, "check your permissions and the limits of the query"
	switch {
	case status == http.StatusBadRequest || status == http.StatusUnprocessableEntity:
		code = exitInvalid
	case status == http.StatusUnauthorized:
		code, reason = exitUnauthacted, "not signed in, or the API key is invalid"
	case status == http.StatusForbidden:
		code, reason = exitPermission, "your account or API key may not read the metrics of this project"
	case status >= http.StatusInternalServerError:
		code, reason = exitUnavailable, "monitoring is not available now; retry in a moment"
	}
	var body struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(raw, &body) == nil && strings.TrimSpace(body.Error) != "" {
		reason = strings.TrimSpace(body.Error)
	}
	return &exitError{code: code, message: fmt.Sprintf("the query was refused (HTTP %d): %s", status, reason)}
}

// promQLRows turns a Prometheus answer into one row for each sample.
func promQLRows(raw []byte) ([][]string, error) {
	invalid := errors.New("monitoring query returned an invalid or unsuccessful response")
	var body struct {
		Status string `json:"status"`
		Data   struct {
			ResultType string          `json:"resultType"`
			Result     json.RawMessage `json:"result"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &body) != nil || body.Status != "success" {
		return nil, invalid
	}
	type sample [2]any // the time in seconds and the value as text
	row := func(series string, s sample) ([]string, error) {
		seconds, isTime := s[0].(float64)
		value, isText := s[1].(string)
		if !isTime || !isText {
			return nil, invalid
		}
		return []string{series, utcTime(int64(seconds)), value}, nil
	}
	if kind := body.Data.ResultType; kind == "scalar" || kind == "string" {
		var one sample
		if json.Unmarshal(body.Data.Result, &one) != nil {
			return nil, invalid
		}
		cells, err := row("-", one)
		return [][]string{cells}, err
	}
	var result []struct {
		Metric map[string]string `json:"metric"`
		Value  *sample           `json:"value"`
		Values []sample          `json:"values"`
	}
	if json.Unmarshal(body.Data.Result, &result) != nil {
		return nil, invalid
	}
	var rows [][]string
	for _, series := range result {
		samples := series.Values
		if series.Value != nil {
			samples = append(samples, *series.Value)
		}
		for _, s := range samples {
			cells, err := row(seriesText(series.Metric), s)
			if err != nil {
				return nil, err
			}
			rows = append(rows, cells)
		}
	}
	return rows, nil
}

// seriesText writes the labels of a series as PromQL does, in a fixed order.
func seriesText(labels map[string]string) string {
	var pairs []string
	for _, name := range slices.Sorted(maps.Keys(labels)) {
		if name != "__name__" {
			pairs = append(pairs, fmt.Sprintf("%s=%q", name, labels[name]))
		}
	}
	if len(pairs) == 0 {
		return defaultString(labels["__name__"], "{}")
	}
	return labels["__name__"] + "{" + strings.Join(pairs, ", ") + "}"
}
