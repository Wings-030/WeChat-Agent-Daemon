package store

import (
	"context"
	"errors"
	"time"
)

type NativeOperation struct {
	Account    string `json:"account"`
	RequestID  string `json:"requestId"`
	Action     string `json:"action"`
	Digest     string `json:"-"`
	UpstreamID string `json:"upstreamId,omitempty"`
	State      string `json:"state"`
	CreatedMS  int64  `json:"createdMs"`
}

const operationFields = "account,request_id,action,digest,upstream_id,state,created_ms"

func (s *Store) NativeOperation(ctx context.Context, account, id string) (NativeOperation, error) {
	var o NativeOperation
	err := s.db.QueryRowContext(ctx, "SELECT "+operationFields+" FROM native_operations WHERE account=? AND request_id=?", account, id).Scan(&o.Account, &o.RequestID, &o.Action, &o.Digest, &o.UpstreamID, &o.State, &o.CreatedMS)
	return o, err
}

// ReserveNativeOperation grants submission to the single insert winner, even
// across restarts. A crash between reservation and HTTP leaves an unknown result.
func (s *Store) ReserveNativeOperation(ctx context.Context, o NativeOperation) (NativeOperation, bool, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO native_operations(account,request_id,action,digest,created_ms)
 VALUES(?,?,?,?,?) ON CONFLICT(account,request_id) DO NOTHING`, o.Account, o.RequestID, o.Action, o.Digest, time.Now().UnixMilli())
	if err != nil {
		return NativeOperation{}, false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return NativeOperation{}, false, err
	}
	existing, err := s.NativeOperation(ctx, o.Account, o.RequestID)
	if err != nil {
		return NativeOperation{}, false, err
	}
	if existing.Action != o.Action || existing.Digest != o.Digest {
		return NativeOperation{}, false, errors.New("request id conflict")
	}
	return existing, n == 1, nil
}

func (s *Store) UpdateNativeOperation(ctx context.Context, o NativeOperation) (NativeOperation, error) {
	_, err := s.db.ExecContext(ctx, `UPDATE native_operations SET upstream_id=?,state=?
 WHERE account=? AND request_id=? AND (upstream_id='' OR upstream_id=?)
 AND state IN ('unknown','queued','running','needs_review','pending')
 AND NOT(state='running' AND ?='queued')`, o.UpstreamID, o.State, o.Account, o.RequestID, o.UpstreamID, o.State)
	if err != nil {
		return NativeOperation{}, err
	}
	return s.NativeOperation(ctx, o.Account, o.RequestID)
}

func (s *Store) RecentNativeOperations(ctx context.Context, account string) ([]NativeOperation, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+operationFields+" FROM native_operations WHERE account=? ORDER BY created_ms DESC LIMIT 100", account)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []NativeOperation{}
	for rows.Next() {
		var o NativeOperation
		if err = rows.Scan(&o.Account, &o.RequestID, &o.Action, &o.Digest, &o.UpstreamID, &o.State, &o.CreatedMS); err != nil {
			return nil, err
		}
		list = append(list, o)
	}
	return list, rows.Err()
}
