package wa

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

func TestLoggerAdapter(t *testing.T) {
	var buf bytes.Buffer
	h := slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo})
	l := NewLogger(slog.New(h), "wa").Sub("Client").Sub("Socket")

	l.Debugf("hidden %d", 1)
	l.Warnf("visible %d", 2)

	out := buf.String()
	if strings.Contains(out, "hidden") {
		t.Errorf("debug line was logged: %s", out)
	}
	for _, want := range []string{"level=WARN", "visible 2", "module=wa/Client/Socket"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %s", want, out)
		}
	}
}
