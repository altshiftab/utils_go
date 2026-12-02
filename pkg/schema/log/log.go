package log

import (
	"log/slog"
	"strings"
)

func ReplaceAttr(groups []string, attr slog.Attr) slog.Attr {
	if len(groups) > 0 {
		return attr
	}

	switch attr.Key {
	case slog.TimeKey:
		attr.Key = "@timestamp"
	case slog.LevelKey:
		// A handler gives the level as the slog.Level it is. The group returned is handed back
		// member by member, with no groups, the level in it as a string: that is left as it is,
		// or it would be grouped again without end.
		if level, ok := attr.Value.Any().(slog.Level); ok {
			return slog.Group("log", slog.String("level", strings.ToLower(level.String())))
		}
	case slog.MessageKey:
		attr.Key = "message"
	}

	return attr
}
