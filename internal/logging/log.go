// Package logging provides a tiny structured logger. No third-party dependency.
package logging

import (
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"
)

type Level int

const (
	Debug Level = iota
	Info
	Warn
	Error
)

var levelNames = map[Level]string{Debug: "DEBUG", Info: "INFO", Warn: "WARN", Error: "ERROR"}

// Logger is a named logger safe for concurrent use.
type Logger struct {
	name string
	mu   sync.Mutex
	out  io.Writer
	min  Level
	json bool
}

func New(name string) *Logger {
	format := strings.ToLower(os.Getenv("LOG_FORMAT"))
	l := &Logger{
		name: name,
		out:  os.Stderr,
		min:  Info,
		json: format == "json",
	}
	switch strings.ToLower(os.Getenv("LOG_LEVEL")) {
	case "debug":
		l.min = Debug
	case "warn":
		l.min = Warn
	case "error":
		l.min = Error
	}
	return l
}

func (l *Logger) log(level Level, format string, args ...any) {
	if level < l.min {
		return
	}
	msg := fmt.Sprintf(format, args...)
	ts := time.Now().Format(time.RFC3339)
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.json {
		fmt.Fprintf(l.out, "{\"ts\":%q,\"level\":%q,\"logger\":%q,\"msg\":%q}\n",
			ts, levelNames[level], l.name, msg)
		return
	}
	fmt.Fprintf(l.out, "%s %-5s [%s] %s\n", ts, levelNames[level], l.name, msg)
}

func (l *Logger) Debug(format string, args ...any) { l.log(Debug, format, args...) }
func (l *Logger) Info(format string, args ...any)  { l.log(Info, format, args...) }
func (l *Logger) Warn(format string, args ...any)  { l.log(Warn, format, args...) }
func (l *Logger) Error(format string, args ...any) { l.log(Error, format, args...) }
