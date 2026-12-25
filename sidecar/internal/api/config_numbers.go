package api

import (
	"log/slog"
	"strconv"
)

func atoi(s string) int {
	n, err := strconv.Atoi(s)
	if err != nil {
		slog.Warn("hotReload: invalid int",
			"value", s, "error", err)
		return 0
	}
	return n
}

func atoi64(s string) int64 {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		slog.Warn("hotReload: invalid int64",
			"value", s, "error", err)
		return 0
	}
	return n
}

func atof(s string) float64 {
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		slog.Warn("hotReload: invalid float",
			"value", s, "error", err)
		return 0
	}
	return f
}
