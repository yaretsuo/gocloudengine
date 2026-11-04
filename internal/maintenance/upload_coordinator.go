package maintenance

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"time"
)

const uploadAdvisoryKey int64 = 0x47435550

var ErrUploadLeadership = errors.New("upload cleanup leadership lost")

// uploadLeader owns a session lock on a pinned connection, never a transaction
// or a transient pool query. Close discards an uncertain session rather than
// returning a possibly still locked connection to the pool.
type uploadLeader struct{ conn *sql.Conn }

func acquireUploadLeader(ctx context.Context, db *sql.DB) (*uploadLeader, error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	leader := &uploadLeader{conn: conn}
	var primary, locked bool
	err = conn.QueryRowContext(ctx, `SELECT NOT pg_is_in_recovery(),pg_try_advisory_lock($1)`, uploadAdvisoryKey).Scan(&primary, &locked)
	if err != nil || !primary || !locked {
		if err != nil || locked {
			leader.discard()
		} else {
			_ = conn.Close()
		}
		if err != nil {
			return nil, err
		}
		if !primary {
			return nil, fmt.Errorf("upload coordinator requires primary")
		}
		return nil, nil
	}
	return leader, nil
}

func (l *uploadLeader) check(ctx context.Context) (time.Time, error) {
	var held bool
	var now time.Time
	err := l.conn.QueryRowContext(ctx, `SELECT clock_timestamp(),NOT pg_is_in_recovery() AND EXISTS(
		SELECT 1 FROM pg_locks WHERE locktype='advisory' AND pid=pg_backend_pid() AND classid=0 AND objid=$1 AND objsubid=1 AND granted)`, uploadAdvisoryKey).Scan(&now, &held)
	if err != nil {
		return now, errors.Join(ErrUploadLeadership, err)
	}
	if !held {
		return now, ErrUploadLeadership
	}
	return now, nil
}

func (l *uploadLeader) discard() {
	_ = l.conn.Raw(func(any) error { return driver.ErrBadConn })
	_ = l.conn.Close()
}

func (l *uploadLeader) close(timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	var unlocked bool
	err := l.conn.QueryRowContext(ctx, `SELECT pg_advisory_unlock($1)`, uploadAdvisoryKey).Scan(&unlocked)
	if err != nil || !unlocked {
		l.discard()
		return errors.Join(ErrUploadLeadership, err)
	}
	return l.conn.Close()
}
