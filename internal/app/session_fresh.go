package app

import (
	"bufio"
	"fmt"

	"github.com/xhcz/sessionman/internal/offload"
	"github.com/xhcz/sessionman/internal/sessions"
)

const (
	freshTurnThreshold = offload.TurnThreshold
	freshHeadUsers     = offload.HeadUsers
	freshTailUsers     = offload.TailUsers
)

func exceedsFreshThreshold(messages []sessions.Message) (int, bool) {
	turns := len(offload.Turns(messages))
	return turns, offload.ExceedsTurnThreshold(messages)
}

func freshHistoryMessage(historyPath string, lines, turns int) sessions.Message {
	return offload.HistoryMessage(historyPath, lines, turns)
}

func freshOffloadTurnCount(messages []sessions.Message) int {
	return offload.OffloadTurnCount(messages)
}

func (a App) freshSessionDetail(detail sessions.Session) (sessions.Session, error) {
	res, err := offload.AutoTrim(detail, a.Sessions.HomeDir, a.logOffloadGCError)
	if err != nil {
		return sessions.Session{}, err
	}
	return res.Session, nil
}

func (a App) confirmLargeContext(reader *bufio.Reader, turns int) (selectionKey, error) {
	fmt.Fprintf(a.Stdout, "Load session · %d turns\r\n\r\n[a] Auto offload  [k] Keep all  [m] Manual  [Esc] Cancel", turns)
	restore, err := makeRaw(a.Stdin)
	if err != nil {
		return selectionCancel, err
	}
	defer restore()
	for {
		value, err := reader.ReadByte()
		if err != nil {
			return selectionCancel, err
		}
		var key selectionKey
		switch value {
		case 'a', 'A':
			key = selectionFresh
		case 'k', 'K':
			key = selectionConfirm
		case 'm', 'M':
			key = selectionManage
		case 3, 27:
			key = selectionCancel
		default:
			continue
		}
		fmt.Fprint(a.Stdout, "\r\n")
		return key, nil
	}
}
