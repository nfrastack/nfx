// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"fmt"
	"os"
	"strings"
	"time"
)

const (
	levelError = iota
	levelWarn
	levelNotice
	levelInfo
	levelDebug
	levelTrace
)

func nfxLogLevel() int {
	raw := os.Getenv("NFX_LOG_LEVEL")
	if raw == "" {
		raw = os.Getenv("CONTAINER_LOG_LEVEL")
	}
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "error", "err":
		return levelError
	case "warn", "warning":
		return levelWarn
	case "notice", "note":
		return levelNotice
	case "info":
		return levelInfo
	case "debug":
		return levelDebug
	case "trace":
		return levelTrace
	}
	return levelNotice
}

func logEmit(level int, format string, args ...any) {
	if level > nfxLogLevel() {
		return
	}
	tag, color := "[INFO]", "\033[32m"
	switch level {
	case levelError:
		tag, color = "[ERROR]", "\033[31m"
	case levelWarn:
		tag, color = "[WARN]", "\033[33m"
	case levelNotice:
		tag, color = "[NOTICE]", "\033[33m"
	case levelDebug:
		tag, color = "[DEBUG]", "\033[35m"
	case levelTrace:
		tag, color = "[TRACE]", "\033[36m"
	}
	if os.Getenv("CONTAINER_COLORIZE_OUTPUT") != "FALSE" {
		tag = color + tag + "\033[0m"
	}
	fmt.Fprintf(os.Stderr, "%s %s "+format, append([]any{time.Now().Format("2006-01-02T15:04:05"), tag}, args...)...)
}

func logErrorf(format string, args ...any)  { logEmit(levelError, format, args...) }
func logWarnf(format string, args ...any)   { logEmit(levelWarn, format, args...) }
func logNoticef(format string, args ...any) { logEmit(levelNotice, format, args...) }
func logInfof(format string, args ...any)   { logEmit(levelInfo, format, args...) }
func logDebugf(format string, args ...any)  { logEmit(levelDebug, format, args...) }
func logTracef(format string, args ...any)  { logEmit(levelTrace, format, args...) }
