package audit

import (
	"bytes"
	"encoding/json"
	"golang.org/x/crypto/blake2b"
	"path/filepath"
	"testing"
)

func TestLegacyCheckpointMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.db")
	s, e := Open(path)
	if e != nil {
		t.Fatal(e)
	}
	raw := bytes.Repeat([]byte("a"), 1<<20)
	old, _ := json.Marshal(map[string]any{"Raw": raw, "Partial": true})
	if e = s.PutCheckpoint("coding:test", "p", old); e != nil {
		t.Fatal(e)
	}
	if e = s.Close(); e != nil {
		t.Fatal(e)
	}
	s, e = Open(path)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	b, e := s.GetCheckpoint("coding:test", "p")
	var v struct {
		Digest  []byte
		Partial bool
		Size    int
	}
	h := blake2b.Sum256(raw)
	if e != nil || len(b) > 200 || json.Unmarshal(b, &v) != nil || !v.Partial || v.Size != len(raw) || !bytes.Equal(h[:], v.Digest) {
		t.Fatalf("checkpoint %d bytes: %v", len(b), e)
	}
}
