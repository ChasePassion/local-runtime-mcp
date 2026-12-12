package audit

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"golang.org/x/crypto/blake2b"
)

func loadCheckpoints(db *sql.DB) (map[[2]string][]byte, error) {
	rows, err := db.Query("SELECT namespace,key,value FROM runtime_checkpoints")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cache := map[[2]string][]byte{}
	for rows.Next() {
		var k [2]string
		var v []byte
		if err = rows.Scan(&k[0], &k[1], &v); err != nil {
			return nil, err
		}
		cache[k] = v
	}
	return cache, rows.Err()
}

// Cache and enqueue under the same lock to preserve read-after-write order.
func (s *Store) GetCheckpoint(namespace, key string) ([]byte, error) {
	s.cpMu.RLock()
	defer s.cpMu.RUnlock()
	return bytes.Clone(s.cp[[2]string{namespace, key}]), nil
}
func (s *Store) PutCheckpoint(namespace, key string, value []byte) error {
	s.cpMu.Lock()
	defer s.cpMu.Unlock()
	k := [2]string{namespace, key}
	if prev, ok := s.cp[k]; ok && bytes.Equal(prev, value) {
		return nil
	}
	value = bytes.Clone(value)
	if !s.writer.enqueue(func(tx *sql.Tx) (func(), error) {
		_, err := tx.Exec(`INSERT INTO runtime_checkpoints(namespace,key,value) VALUES(?,?,?) ON CONFLICT(namespace,key) DO UPDATE SET value=excluded.value`, namespace, key, value)
		return nil, err
	}) {
		return errors.New("checkpoint queue unavailable")
	}
	s.cp[k] = value
	return nil
}
func (s *Store) DeleteCheckpoint(namespace, key string) error {
	return s.deleteCheckpoints(namespace, key, false)
}
func (s *Store) ClearCheckpoints(namespace string) error {
	return s.deleteCheckpoints(namespace, "", true)
}
func (s *Store) deleteCheckpoints(namespace, key string, all bool) error {
	s.cpMu.Lock()
	defer s.cpMu.Unlock()
	if !s.writer.enqueue(func(tx *sql.Tx) (func(), error) {
		_, err := tx.Exec("DELETE FROM runtime_checkpoints WHERE namespace=? AND (? OR key=?)", namespace, all, key)
		return nil, err
	}) {
		return errors.New("checkpoint queue unavailable")
	}
	if all {
		for k := range s.cp {
			if k[0] == namespace {
				delete(s.cp, k)
			}
		}
	} else {
		delete(s.cp, [2]string{namespace, key})
	}
	return nil
}

// Convert only legacy coding snapshots. Directory and task state have different schemas.
func compactFiles(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.Query(`SELECT namespace,key,value FROM runtime_checkpoints WHERE namespace LIKE 'coding:%' AND key<>'' AND instr(value,'"Raw"')>0`)
	if err != nil {
		return err
	}
	type update struct {
		ns, key string
		data    []byte
	}
	var changes []update
	for rows.Next() {
		var u update
		if err = rows.Scan(&u.ns, &u.key, &u.data); err != nil {
			return err
		}
		var old struct {
			Raw     []byte
			Format  json.RawMessage
			Partial bool
		}
		if json.Unmarshal(u.data, &old) != nil || old.Raw == nil {
			continue
		}
		h := blake2b.Sum256(old.Raw)
		u.data, err = json.Marshal(map[string]any{"Digest": h[:], "Size": len(old.Raw), "Format": old.Format, "Partial": old.Partial})
		if err != nil {
			return err
		}
		changes = append(changes, u)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	for _, u := range changes {
		if _, err = tx.Exec("UPDATE runtime_checkpoints SET value=? WHERE namespace=? AND key=?", u.data, u.ns, u.key); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err == nil && len(changes) > 0 {
		_, err = db.Exec("PRAGMA incremental_vacuum")
	}
	return err
}
