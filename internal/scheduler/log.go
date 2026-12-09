package scheduler

import "log/slog"

func logWarn(msg string, err error) { slog.Warn(msg, "err", err) }
