package config

import (
	"errors"
	"net/url"
	"strconv"
	"strings"
	"unicode"
)

var errPublicURL = errors.New("enter the whole address, for example https://sage.example.com")

// PublicURL accepts an optional browser address. Never echo userinfo, query
// strings or fragments in errors, logs or outbound messages.
func PublicURL(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	u, err := url.Parse(raw)
	if err != nil || len(raw) > 200 || u.User != nil || u.Hostname() == "" ||
		(u.Scheme != "https" && u.Scheme != "http") || strings.ContainsAny(raw, "?#\\") ||
		strings.HasSuffix(u.Host, ":") || strings.IndexFunc(raw, unicode.IsSpace) >= 0 ||
		strings.IndexFunc(u.Path, unicode.IsControl) >= 0 || strings.Contains(u.Path, "\\") {
		return "", errPublicURL
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return "", errPublicURL
		}
	}
	for _, part := range strings.Split(u.Path, "/") {
		if part == ".." || part == "." {
			return "", errPublicURL
		}
	}
	return strings.TrimRight(raw, "/"), nil
}

func (a *APIConfig) validatePublicURL() error {
	v, err := PublicURL(a.PublicURL)
	if err == nil {
		a.PublicURL = v
	}
	return err
}
