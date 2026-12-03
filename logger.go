package main

import (
	"fmt"
	"os"

	waLog "go.mau.fi/whatsmeow/util/log"
)

// stderrLogger routes whatsmeow logs to stderr so the MCP stdio channel on
// stdout stays clean (stdout corruption breaks JSON-RPC framing).
type stderrLogger struct {
	module string
	debug  bool
}

func newStderrLogger(module string, debug bool) *stderrLogger {
	return &stderrLogger{module: module, debug: debug}
}

func (l *stderrLogger) Debugf(msg string, args ...any) {
	if l.debug {
		fmt.Fprintf(os.Stderr, "[DEBUG] %s: "+msg+"\n", append([]any{l.module}, args...)...)
	}
}

func (l *stderrLogger) Infof(msg string, args ...any) {
	fmt.Fprintf(os.Stderr, "[INFO] %s: "+msg+"\n", append([]any{l.module}, args...)...)
}

func (l *stderrLogger) Warnf(msg string, args ...any) {
	fmt.Fprintf(os.Stderr, "[WARN] %s: "+msg+"\n", append([]any{l.module}, args...)...)
}

func (l *stderrLogger) Errorf(msg string, args ...any) {
	fmt.Fprintf(os.Stderr, "[ERROR] %s: "+msg+"\n", append([]any{l.module}, args...)...)
}

func (l *stderrLogger) Sub(module string) waLog.Logger {
	return &stderrLogger{module: l.module + "/" + module, debug: l.debug}
}
