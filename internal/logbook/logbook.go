// Package logbook prints traditional one-line logs to stdout. They are not exported,
// so the demo can compare them with the wide spans.
package logbook

import (
	"fmt"
	"io"
	"os"
	"sync"
	"time"
)

var (
	mu  sync.Mutex
	out io.Writer = os.Stdout
)

func Info(component, format string, args ...any) { write("INFO", component, format, args...) }
func Warn(component, format string, args ...any) { write("WARN", component, format, args...) }

func write(level, component, format string, args ...any) {
	mu.Lock()
	defer mu.Unlock()
	fmt.Fprintf(out, "%s %-4s [%s] %s\n", time.Now().UTC().Format("2006-01-02 15:04:05.000"), level, component, fmt.Sprintf(format, args...))
}
