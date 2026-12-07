package app

import (
	"github.com/xhcz/sessionman/internal/offload"
	"github.com/xhcz/sessionman/internal/sessions"
)

const (
	offloadHistoryPrefix = offload.HistoryPrefix
	offloadHistorySuffix = offload.HistorySuffix
)

func offloadHistoryDir(homeDir string) string {
	return offload.HistoryDir(homeDir)
}

func (a App) offloadSessionHistory(history sessions.Session) (sessions.Message, error) {
	msg, _, err := offload.WriteHistory(history, a.Sessions.HomeDir, a.logOffloadGCError)
	return msg, err
}

// Expand before selection so history pointers never become selectable turns.
func loadSessionHistory(detail sessions.Session) (sessions.Session, bool, error) {
	return offload.Expand(detail)
}

func offloadHistoryPath(message sessions.Message) string {
	path, _ := offload.HistoryPath(message)
	return path
}

func repairYAMLBlockScalarTabs(data []byte) []byte {
	return offload.RepairYAMLBlockScalarTabs(data)
}
