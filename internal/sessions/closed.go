package sessions

import (
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/xhcz/sessionman/internal/nativedirs"
)

type ClosedSession struct {
	Agent    string    `json:"agent"`
	ID       string    `json:"session_id"`
	ClosedAt time.Time `json:"closed_at"`
}

func (s Service) closedPath() string {
	if sessionDir := strings.TrimSpace(nativedirs.FromEnv().SessionDir); sessionDir != "" {
		return filepath.Join(sessionDir, ".sessionman-closed.db")
	}
	return filepath.Join(s.HomeDir, ".local", "state", "sessionman", "closed-sessions.db")
}

func (s Service) legacyClosedPath() string {
	return filepath.Join(s.HomeDir, ".sessionman", "closed-sessions.db")
}

func (s Service) closedDatabase(readOnly bool) (*sql.DB, error) {
	return closedDatabaseAt(s.closedPath(), readOnly)
}

func closedDatabaseAt(dbPath string, readOnly bool) (*sql.DB, error) {
	path := filepath.ToSlash(dbPath)
	if !readOnly {
		if err := os.MkdirAll(filepath.Dir(dbPath), 0700); err != nil {
			return nil, err
		}
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	params := url.Values{"_pragma": {"busy_timeout(5000)"}}
	if readOnly {
		params.Set("mode", "ro")
	}
	u := url.URL{Scheme: "file", Path: path, RawQuery: params.Encode()}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

func (s Service) SaveClosed(agent, id string, closedAt time.Time) error {
	if agentSpecByID(agent) == nil || id == "" || closedAt.IsZero() {
		return fmt.Errorf("closed session requires a supported agent, session ID and timestamp")
	}
	db, err := s.closedDatabase(false)
	if err != nil {
		return err
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS closed_sessions (agent TEXT NOT NULL, session_id TEXT NOT NULL, closed_at INTEGER NOT NULL, PRIMARY KEY (agent, session_id))`); err != nil {
		return err
	}
	_, err = db.Exec(`INSERT INTO closed_sessions (agent, session_id, closed_at) VALUES (?, ?, ?) ON CONFLICT (agent, session_id) DO UPDATE SET closed_at=MAX(closed_sessions.closed_at, excluded.closed_at)`, agent, id, closedAt.UnixNano())
	return err
}

func (s Service) LatestClosed() (ClosedSession, bool, error) {
	dbPath := s.closedPath()
	_, err := os.Stat(dbPath)
	if os.IsNotExist(err) {
		if strings.TrimSpace(nativedirs.FromEnv().SessionDir) != "" {
			return ClosedSession{}, false, nil
		}
		legacy := s.legacyClosedPath()
		if _, legacyErr := os.Stat(legacy); os.IsNotExist(legacyErr) {
			return ClosedSession{}, false, nil
		} else if legacyErr != nil {
			return ClosedSession{}, false, legacyErr
		}
		dbPath = legacy
	} else if err != nil {
		return ClosedSession{}, false, err
	}
	db, err := closedDatabaseAt(dbPath, true)
	if err != nil {
		return ClosedSession{}, false, err
	}
	defer db.Close()
	var latest ClosedSession
	var nanoseconds int64
	err = db.QueryRow(`SELECT agent, session_id, closed_at FROM closed_sessions ORDER BY closed_at DESC, agent, session_id LIMIT 1`).Scan(&latest.Agent, &latest.ID, &nanoseconds)
	if errors.Is(err, sql.ErrNoRows) || isMissingClosedTableError(err) {
		return ClosedSession{}, false, nil
	}
	if err != nil {
		return ClosedSession{}, false, err
	}
	latest.ClosedAt = time.Unix(0, nanoseconds).UTC()
	return latest, true, nil
}

func isMissingClosedTableError(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "no such table")
}
