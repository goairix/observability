package otlphttp

import "testing"

func TestEndpoint(t *testing.T) {
	for _, tc := range []struct {
		raw, path string
		bare      bool
		want      string
	}{
		{"127.0.0.1:4318", "/v1/logs", true, "http://127.0.0.1:4318/v1/logs"},
		{"[::1]:4318", "/v1/logs", true, "http://[::1]:4318/v1/logs"},
		{"http://collector:4318/", "/v1/traces", false, "http://collector:4318/v1/traces"},
		{"https://collector", "/v1/metrics", false, "https://collector/v1/metrics"},
		{"https://collector/tenant/a/logs", "/v1/logs", true, "https://collector/tenant/a/logs"},
		{"https://collector/tenant%20a/logs", "/v1/logs", true, "https://collector/tenant%20a/logs"},
		{"", "/v1/logs", true, ""},
		{"collector", "/v1/logs", true, ""},
		{"collector:4318", "/v1/metrics", false, ""},
		{"ftp://collector:4318", "/v1/logs", true, ""},
		{"http:///v1/logs", "/v1/logs", true, ""},
		{"http://:4318", "/v1/logs", true, ""},
		{"collector:abc", "/v1/logs", true, ""},
		{"collector:4318/path", "/v1/logs", true, ""},
		{"collector/path:4318", "/v1/logs", true, ""},
		{"https://collector:", "/v1/logs", true, ""},
		{"https://collector/tenant%2Fa/logs", "/v1/logs", true, ""},
		{"https://collector:65536", "/v1/logs", true, ""},
		{"https://collector/v1/logs?token=secret", "/v1/logs", true, ""},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			got, err := Endpoint(tc.raw, tc.path, tc.bare)
			if got != tc.want || (err == nil) != (tc.want != "") {
				t.Errorf("Endpoint = %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}
