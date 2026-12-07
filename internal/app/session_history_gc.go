package app

import (
	"fmt"
	"os"
	"time"

	"github.com/xhcz/sessionman/internal/offload"
)

const defaultOffloadRetention = offload.HistoryRetention

func isOffloadHistoryFilename(name string) bool {
	return offload.IsHistoryFilename(name)
}

func (a App) gcOffloadHistory(keepPath string) error {
	return offload.GCHistoryFiles(a.Sessions.HomeDir, keepPath, time.Now(), defaultOffloadRetention)
}

func (a App) logOffloadGCError(err error) {
	if err != nil && a.Stderr != nil && (a.debug || os.Getenv("SM_LOG") == "debug") {
		fmt.Fprintf(a.Stderr, "sm: offload history gc: %v\n", err)
	}
}

func gcOffloadHistoryFiles(homeDir, keepPath string, now time.Time, retention time.Duration) error {
	return offload.GCHistoryFiles(homeDir, keepPath, now, retention)
}
