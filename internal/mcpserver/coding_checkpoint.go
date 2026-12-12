package mcpserver

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/hicancan/local-runtime-mcp/internal/filesystem"
	"golang.org/x/crypto/blake2b"
)

type fileCheckpoint struct {
	ViewOnly              bool   `json:",omitempty"`
	Raw                   []byte `json:",omitempty"`
	Digest                []byte
	Size, ModTimeUnixNano int64
	Format                filesystem.TextFormat
	Partial               bool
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
	s.mu.Lock()
	rec, ok := s.files[key]
	s.mu.Unlock()
	if ok {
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
	rec = codingRecord{format: c.Format, partial: c.Partial || c.ViewOnly}
	if c.Raw != nil {
		rec.digest = blake2b.Sum256(c.Raw)
	} else if len(c.Digest) == 32 {
		copy(rec.digest[:], c.Digest)
	} else {
		return rec, false, fmt.Errorf("invalid file checkpoint")
	}
	return rec, true, nil
}
func (s *codingSession) rememberFile(key string, rec codingRecord) error {
	if rec.viewOnly && rec.tail > 0 && len(rec.raw) <= 256<<10 {
		if text, _, err := filesystem.DecodeCodingText(rec.raw); err == nil {
			lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
			rec.view = strings.Join(lines[max(0, len(lines)-rec.tail):], "\n")
		}
	}
	rec.digest = blake2b.Sum256(rec.raw)
	c := fileCheckpoint{Digest: rec.digest[:], Size: int64(len(rec.raw)), Format: rec.format, Partial: rec.partial, ViewOnly: rec.viewOnly}
	if info, e := os.Stat(key); e == nil {
		c.ModTimeUnixNano = info.ModTime().UnixNano()
		rec.mtime = c.ModTimeUnixNano
	}
	if len(rec.raw) > 256<<10 {
		rec.raw = nil
		rec.view = ""
	}
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := slices.Index(s.recent, key); i >= 0 {
		s.recent = slices.Delete(s.recent, i, i+1)
	}
	if rec.raw != nil {
		s.recent = append(s.recent, key)
	}
	if len(s.recent) > 64 {
		k := s.recent[0]
		old := s.files[k]
		old.raw = nil
		s.files[k] = old
		s.recent = s.recent[1:]
	}
	s.files[key] = rec
	if s.store == nil {
		return nil
	}
	if err = s.saveDirectory(); err != nil {
		return err
	}
	return s.store.PutCheckpoint("coding:"+s.id, key, b)
}
func (s *codingSession) forgetFile(key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.files, key)
	if i := slices.Index(s.recent, key); i >= 0 {
		s.recent = slices.Delete(s.recent, i, i+1)
	}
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
