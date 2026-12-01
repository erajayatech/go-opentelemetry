package otelutil

import (
	"fmt"
	"math"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
)

// ValidateConfigFromEnv checks the library's environment contract without changing
// globals or connecting to an exporter. Errors identify fields, never values.
// Optional for deployment checks: NewTracerProvider warns and falls back instead
// of failing startup for invalid configuration.
func ValidateConfigFromEnv() error {
	if _, err := sampleRate(); err != nil {
		return err
	}
	return validateExporterConfig()
}

func sampleRate() (float64, error) {
	v := os.Getenv("OTEL_SAMPLE_RATE")
	if v == "" {
		return 1, nil
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f < 0 || f > 1 {
		return 1, fmt.Errorf("OTEL_SAMPLE_RATE must be a finite number in [0,1]")
	}
	return f, nil
}

func validateExporterConfig() error {
	backend := strings.ToLower(os.Getenv("OTEL_EXPORTER"))
	if backend != "" && backend != "jaeger" && backend != "datadog" {
		return fmt.Errorf("OTEL_EXPORTER must be empty, jaeger or datadog")
	}
	protocol := os.Getenv("OTEL_EXPORTER_OTLP_PROTOCOL")
	if protocol != "" && protocol != "grpc" && protocol != "http/protobuf" {
		return fmt.Errorf("OTEL_EXPORTER_OTLP_PROTOCOL must be empty, grpc or http/protobuf")
	}
	insecure := strings.ToLower(os.Getenv("OTEL_EXPORTER_OTLP_INSECURE"))
	if insecure != "" && insecure != "true" && insecure != "false" {
		return fmt.Errorf("OTEL_EXPORTER_OTLP_INSECURE must be empty, true or false")
	}
	if backend == "" {
		return nil
	} // endpoint is unused when export is explicitly disabled
	if backend == "jaeger" && protocol == "http/protobuf" {
		return fmt.Errorf("OTEL_EXPORTER_OTLP_PROTOCOL must be grpc for jaeger")
	}
	_, _, err := parseExporterEndpoint(os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT"), backend == "datadog" && protocol == "http/protobuf")
	return err
}

// parseExporterEndpoint is shared by preflight and the HTTP builder so the SDK
// receives exactly the authority and transport that were validated.
func parseExporterEndpoint(endpoint string, allowHTTP bool) (authority, scheme string, err error) {
	authority, scheme = endpoint, "https"
	if allowHTTP && strings.Contains(endpoint, "://") {
		u, parseErr := url.Parse(endpoint)
		// net/url discards an empty fragment delimiter, so check raw bytes too.
		if parseErr != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || strings.Contains(endpoint, "#") || u.Opaque != "" {
			return "", "", fmt.Errorf("OTEL_EXPORTER_OTLP_ENDPOINT requires http(s)://host:port or host:port without credentials, path, query or fragment")
		}
		authority, scheme = u.Host, u.Scheme
	}
	// SplitHostPort and Atoi alone accept authorities (for example a signed
	// port or a pipe in the host) that net/http rejects when the SDK exports.
	// Parse bare authorities with the same URL grammar as explicit HTTP URLs.
	// Do not return parseErr: it includes the potentially sensitive endpoint.
	u, parseErr := url.Parse(scheme + "://" + authority)
	host, port, err := net.SplitHostPort(authority)
	n, portErr := strconv.Atoi(port)
	if parseErr != nil || u.Host != authority || err != nil || host == "" || strings.ContainsAny(host, "/?#@ \\%	\r\n") || portErr != nil || n < 1 || n > 65535 {
		return "", "", fmt.Errorf("OTEL_EXPORTER_OTLP_ENDPOINT requires a valid host:port (HTTP may use http(s) scheme)")
	}
	return authority, scheme, nil
}
