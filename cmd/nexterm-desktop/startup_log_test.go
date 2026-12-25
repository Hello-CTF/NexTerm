package main

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

func TestStartupLogKeepsRecordsUntilTheLogFileExists(t *testing.T) {
	log := &startupLog{}
	logger := log.logger().With("part", "wails")
	logger.Info("early")
	logger.Debug("dropped")
	var output bytes.Buffer
	log.attach(slog.NewTextHandler(&output, nil))
	logger.Info("late")
	got := output.String()
	if strings.Count(got, "part=wails") != 2 || strings.Count(got, "early") != 1 || strings.Count(got, "late") != 1 || strings.Contains(got, "dropped") {
		t.Fatalf("log = %s", got)
	}
}
