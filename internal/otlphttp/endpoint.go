package otlphttp

import (
	"errors"
	"net"
	"net/url"
	"strconv"
	"strings"
)

// Endpoint returns the signal-specific OTLP/HTTP URL. Older log
// configurations may supply a host:port pair without a scheme.
func Endpoint(raw, defaultPath string, allowBare bool) (string, error) {
	if allowBare && !strings.Contains(raw, "://") {
		host, port, err := net.SplitHostPort(raw)
		if err != nil || host == "" || port == "" || strings.ContainsAny(raw, "/?#@") {
			return "", errors.New("endpoint must be an HTTP(S) URL or host:port")
		}
		raw = "http://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return "", errors.New("endpoint must be an HTTP(S) URL with a host")
	}
	if strings.HasSuffix(u.Host, ":") || (!strings.HasPrefix(u.Host, "[") && strings.Contains(u.Hostname(), ":")) {
		return "", errors.New("invalid endpoint host or port")
	}
	if port := u.Port(); port != "" {
		if _, err := strconv.ParseUint(port, 10, 16); err != nil {
			return "", errors.New("invalid endpoint port")
		}
	}
	// The exporters only consume scheme, host and path.
	if u.User != nil || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("endpoint cannot include credentials, a query or a fragment")
	}
	// The exporters reconstruct the URL from its decoded path, losing e.g. %2F.
	if u.EscapedPath() != (&url.URL{Path: u.Path}).EscapedPath() || strings.TrimSpace(u.Path) != u.Path {
		return "", errors.New("endpoint path cannot be preserved by the OTLP exporter")
	}
	if u.Path == "" || u.Path == "/" {
		u.Path = defaultPath
	}
	return u.String(), nil
}
