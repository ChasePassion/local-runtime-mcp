package audit

import (
	"database/sql"
	"errors"
)

// Checkpoints share the existing WAL connection and survive daemon shutdown.
func (s *Store) GetCheckpoint(namespace, key string) ([]byte, error) {
	var value []byte
	err := s.db.QueryRow(`SELECT value FROM runtime_checkpoints WHERE namespace=? AND key=?`, namespace, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return value, err
}
func (s *Store) PutCheckpoint(namespace, key string, value []byte) error {
	_, err := s.db.Exec(`INSERT INTO runtime_checkpoints(namespace,key,value) VALUES(?,?,?) ON CONFLICT(namespace,key) DO UPDATE SET value=excluded.value`, namespace, key, value)
	return err
}
func (s *Store) DeleteCheckpoint(namespace, key string) error {
	_, err := s.db.Exec(`DELETE FROM runtime_checkpoints WHERE namespace=? AND key=?`, namespace, key)
	return err
}
func (s *Store) ClearCheckpoints(namespace string) error {
	_, err := s.db.Exec(`DELETE FROM runtime_checkpoints WHERE namespace=?`, namespace)
	return err
}
