package httpclient

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const defaultRequestTimeout = 30 * time.Second

// NewDefaultClient constructs an HTTP client with the backend telemetry timeout.
func NewDefaultClient() *http.Client {
	return &http.Client{Timeout: defaultRequestTimeout}
}

// GetJSON sends an HTTP GET request, validates a 2xx response, and decodes the JSON body.
func GetJSON[T any](ctx context.Context, client *http.Client, rawURL, opLabel string) (T, error) {
	var zero T
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return zero, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return zero, fmt.Errorf("%s failed: %w", opLabel, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return zero, err
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return zero, fmt.Errorf("%s returned HTTP %d: %s", opLabel, resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var decoded T
	if err := json.Unmarshal(body, &decoded); err != nil {
		return zero, fmt.Errorf("failed to parse %s response: %w", opLabel, err)
	}
	return decoded, nil
}

// ProbeHealth verifies that a dependency's readiness endpoint responds with HTTP 200.
func ProbeHealth(ctx context.Context, client *http.Client, healthURL, component string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, healthURL, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("%s health check failed: %w", component, err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s unhealthy: status %d", component, resp.StatusCode)
	}
	return nil
}
