package mcpserver

import (
	"encoding/json"
	"fmt"

	"github.com/hicancan/local-runtime-mcp/internal/filesystem"
)

type fileCheckpoint struct {
	Raw     []byte
	Format  filesystem.TextFormat
	Partial bool
}
type directoryCheckpoint struct{ CWD, Workspace string }

func (s *codingSession) restoreDirectory() {
	if s.store == nil {
		return
	}
	b, err := s.store.GetCheckpoint("coding:"+s.id, "")
	if err == nil && b != nil {
		var d directoryCheckpoint
		err = json.Unmarshal(b, &d)
		if err == nil {
			s.cwd, s.workspace = d.CWD, d.Workspace
		}
	}
	s.restoreErr = err
}
func (s *codingSession) saveDirectory() error {
	if s.store == nil {
		return nil
	}
	b, err := json.Marshal(directoryCheckpoint{s.cwd, s.workspace})
	if err == nil {
		err = s.store.PutCheckpoint("coding:"+s.id, "", b)
	}
	return err
}
func (s *codingSession) fileRecord(key string) (codingRecord, bool, error) {
	if rec, ok := s.files[key]; ok {
		return rec, true, nil
	}
	if s.store == nil {
		return codingRecord{}, false, nil
	}
	b, err := s.store.GetCheckpoint("coding:"+s.id, key)
	if err != nil || b == nil {
		return codingRecord{}, false, err
	}
	var c fileCheckpoint
	if err = json.Unmarshal(b, &c); err != nil {
		return codingRecord{}, false, err
	}
	rec := codingRecord{raw: c.Raw, format: c.Format, partial: c.Partial}
	s.files[key] = rec
	return rec, true, nil
}
func (s *codingSession) rememberFile(key string, rec codingRecord) error {
	s.files[key] = rec
	if s.store == nil {
		return nil
	}
	if err := s.saveDirectory(); err != nil {
		return fmt.Errorf("checkpoint working directory: %w", err)
	}
	b, err := json.Marshal(fileCheckpoint{rec.raw, rec.format, rec.partial})
	if err == nil {
		err = s.store.PutCheckpoint("coding:"+s.id, key, b)
	}
	if err != nil {
		return fmt.Errorf("file state updated in memory but checkpoint failed; Read before retrying: %w", err)
	}
	return nil
}
func (s *codingSession) forgetFile(key string) error {
	delete(s.files, key)
	if s.store == nil {
		return nil
	}
	return s.store.DeleteCheckpoint("coding:"+s.id, key)
}
func (m *Managed) restoreActiveTasks() {
	if m.checkpoints == nil {
		return
	}
	b, err := m.checkpoints.GetCheckpoint("active_tasks", m.wire)
	if err == nil && b != nil {
		err = json.Unmarshal(b, &m.activeTasks)
	}
	m.checkpointErr = err
	for key := range m.activeTasks {
		m.taskOrder = append(m.taskOrder, key)
	}
}
func (m *Managed) saveActiveTasksLocked() error {
	if m.checkpoints == nil {
		return nil
	}
	b, err := json.Marshal(m.activeTasks)
	if err == nil {
		err = m.checkpoints.PutCheckpoint("active_tasks", m.wire, b)
	}
	m.checkpointErr = err
	return err
}
